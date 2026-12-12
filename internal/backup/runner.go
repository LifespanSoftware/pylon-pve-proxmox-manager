// Package backup runs backup and restore jobs: vzdump streams straight into an
// S3 multipart upload (optionally age-encrypted on the way), so a backup never
// needs local disk space the size of the guest.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

var Version = "dev"

type GuestResult struct {
	VMID   int    `json:"vmid"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Node   string `json:"node,omitempty"`
	Status string `json:"status"` // queued | running | ok | error | skipped
	// Check is the archive's verification result (ok | partial | failed),
	// when it was checked; Note says what was checked.
	Check    string  `json:"check,omitempty"`
	Note     string  `json:"note,omitempty"`
	Error    string  `json:"error,omitempty"`
	Key      string  `json:"key,omitempty"`
	Bytes    int64   `json:"bytes"`
	Duration float64 `json:"durationSeconds"`
	Pruned   int     `json:"pruned"`
	bytes    atomic.Int64
}

type Run struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // backup | restore
	JobID    string         `json:"jobId,omitempty"`
	JobName  string         `json:"jobName"`
	TargetID string         `json:"targetId"`
	Trigger  string         `json:"trigger"` // schedule | manual
	User     string         `json:"user,omitempty"`
	Started  time.Time      `json:"started"`
	Finished *time.Time     `json:"finished,omitempty"`
	Status   string         `json:"status"` // running | ok | warning | error
	Guests   []*GuestResult `json:"guests"`
	Log      []string       `json:"log,omitempty"`

	mu     sync.Mutex
	cancel context.CancelFunc
}

// update mutates run or guest fields under the run lock.
func (r *Run) update(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn()
}

func (r *Run) logf(format string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, a...)
	if len(r.Log) >= 5000 {
		r.Log = r.Log[1:]
	}
	r.Log = append(r.Log, line)
}

// Snapshot returns a copy safe to serialise while the run is in progress.
func (r *Run) Snapshot(withLog bool) *Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := &Run{ID: r.ID, Kind: r.Kind, JobID: r.JobID, JobName: r.JobName, TargetID: r.TargetID, Trigger: r.Trigger,
		User: r.User, Started: r.Started, Finished: r.Finished, Status: r.Status}
	for _, g := range r.Guests {
		gc := &GuestResult{VMID: g.VMID, Type: g.Type, Name: g.Name, Node: g.Node, Status: g.Status, Error: g.Error, Check: g.Check, Note: g.Note,
			Key: g.Key, Bytes: max(g.Bytes, g.bytes.Load()), Duration: g.Duration, Pruned: g.Pruned}
		c.Guests = append(c.Guests, gc)
	}
	if withLog {
		c.Log = append([]string(nil), r.Log...)
	}
	return c
}

type Runner struct {
	Cfg     *config.Store
	PVE     *pve.Client
	DataDir string

	// Local runs backups and restores on this node.
	Local *LocalExecutor
	// Remote returns the executor for another node (a paired Pylon agent),
	// or nil if that node has none. Nil means single-node.
	Remote func(node string) Executor

	// OnFinished is called after each run ends (the error log records
	// failed ones). May be nil.
	OnFinished func(run *Run)

	mu       sync.Mutex
	runs     []*Run
	saveMu   sync.Mutex // serialises writes of runs.json
	verified *verifications
}

func NewRunner(cfg *config.Store, client *pve.Client, dataDir string) *Runner {
	r := &Runner{Cfg: cfg, PVE: client, DataDir: dataDir, verified: openVerifications(dataDir),
		Local: &LocalExecutor{PVE: client, DataDir: dataDir, Conf: func() config.PVE { return cfg.Get().PVE }}}
	r.load()
	r.Local.CleanupLeftovers()
	return r
}

// executor returns who runs work for guests on node, or nil if nobody can.
func (r *Runner) executor(node string) Executor {
	if node == r.Cfg.Get().PVE.Node {
		return r.Local
	}
	if r.Remote != nil {
		return r.Remote(node)
	}
	return nil
}

// runEvents feeds an executor's reports into a run and one of its guests.
type runEvents struct {
	run *Run
	gr  *GuestResult
}

func (e runEvents) Logf(format string, a ...any) { e.run.logf(format, a...) }
func (e runEvents) AddBytes(n int64)             { e.gr.bytes.Add(n) }

func (r *Runner) runsFile() string { return filepath.Join(r.DataDir, "runs.json") }

func (r *Runner) load() {
	b, err := os.ReadFile(r.runsFile())
	if err != nil {
		return
	}
	var runs []*Run
	if json.Unmarshal(b, &runs) == nil {
		for _, x := range runs {
			if x.Status == "running" { // process died mid-run
				x.Status = "error"
				x.logf("Pylon restarted while this run was in progress")
			}
		}
		r.runs = runs
	}
}

func (r *Runner) save() {
	r.mu.Lock()
	snaps := make([]*Run, 0, len(r.runs))
	for _, x := range r.runs {
		snaps = append(snaps, x.Snapshot(true))
	}
	r.mu.Unlock()
	b, _ := json.Marshal(snaps)
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	tmp := r.runsFile() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, r.runsFile())
	}
}

func (r *Runner) add(run *Run) {
	r.mu.Lock()
	r.runs = append([]*Run{run}, r.runs...)
	if len(r.runs) > 300 {
		r.runs = r.runs[:300]
	}
	r.mu.Unlock()
	r.save()
}

func (r *Runner) Runs() []*Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Run, 0, len(r.runs))
	for _, x := range r.runs {
		out = append(out, x.Snapshot(false))
	}
	return out
}

func (r *Runner) Get(id string) (*Run, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.runs {
		if x.ID == id {
			return x.Snapshot(true), true
		}
	}
	return nil, false
}

// Delete removes finished runs from the history. Running runs are kept.
// It returns how many were removed.
func (r *Runner) Delete(match func(*Run) bool) int {
	r.mu.Lock()
	kept := r.runs[:0]
	n := 0
	for _, x := range r.runs {
		x.mu.Lock()
		del := x.Status != "running" && match(x)
		x.mu.Unlock()
		if del {
			n++
			continue
		}
		kept = append(kept, x)
	}
	r.runs = kept
	r.mu.Unlock()
	if n > 0 {
		r.save()
	}
	return n
}

func (r *Runner) Cancel(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.runs {
		if x.ID == id && x.cancel != nil && x.Status == "running" {
			x.cancel()
			return true
		}
	}
	return false
}

func (r *Runner) finish(run *Run) {
	now := time.Now()
	run.mu.Lock()
	run.Finished = &now
	run.cancel = nil
	if run.Status == "running" {
		run.Status = "ok"
		for _, g := range run.Guests {
			if g.Status == "error" {
				run.Status = "warning"
			}
		}
		allFailed := len(run.Guests) > 0
		for _, g := range run.Guests {
			if g.Status != "error" {
				allFailed = false
			}
		}
		if allFailed {
			run.Status = "error"
		}
	}
	run.mu.Unlock()
	r.save()
	if r.OnFinished != nil {
		r.OnFinished(run.Snapshot(true))
	}
}

// StartJob starts a backup job in the background and returns its run id.
func (r *Runner) StartJob(job config.Job, auth pve.Auth, trigger, user string) (string, error) {
	cfg := r.Cfg.Get()
	target, ok := cfg.Target(job.TargetID)
	if !ok {
		return "", fmt.Errorf("job %q: target not found", job.Name)
	}
	store, err := s3store.New(target)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "backup", JobID: job.ID, JobName: job.Name, TargetID: target.ID,
		Trigger: trigger, User: user, Started: time.Now(), Status: "running", cancel: cancel}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		if err := r.runJob(ctx, run, job, target, store, auth, cfg.PVE); err != nil {
			run.logf("ERROR: %v", err)
			run.update(func() { run.Status = "error" })
		}
	}()
	return run.ID, nil
}

// guests finds the guests a job covers, wherever they are in the cluster
// right now, so a job follows a guest that migrated. For "all guests" jobs,
// guests on nodes without Pylon are left out and counted in skipped.
func (r *Runner) guests(ctx context.Context, job config.Job, auth pve.Auth, local string) ([]pve.Resource, map[string]int, error) {
	res, err := r.PVE.Resources(ctx, auth, "vm")
	if err != nil {
		return nil, nil, fmt.Errorf("list guests: %w", err)
	}
	want := map[int]bool{}
	for _, id := range job.VMIDs {
		want[id] = true
	}
	excl := map[int]bool{}
	for _, id := range job.Exclude {
		excl[id] = true
	}
	var out []pve.Resource
	skipped := map[string]int{}
	for _, g := range res {
		if g.Template == 1 || excl[g.VMID] {
			continue
		}
		switch {
		case want[g.VMID]:
			out = append(out, g)
		case job.All:
			if r.executor(g.Node) == nil {
				skipped[g.Node]++
				continue
			}
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VMID < out[j].VMID })
	if len(out) == 0 {
		return nil, skipped, noGuestsError(res, job, auth, local)
	}
	return out, skipped, nil
}

// noGuestsError explains why a job matched nothing, which is almost always
// one of: the credentials can't see any guests (an API token with Privilege
// Separation on), there's no Pylon where the guests are, or they no longer exist.
func noGuestsError(res []pve.Resource, job config.Job, auth pve.Auth, local string) error {
	who := "your Proxmox account"
	if auth.APIToken != "" {
		id := auth.APIToken
		if i := strings.Index(id, "="); i > 0 {
			id = id[:i]
		}
		who = "the API token " + id
	}
	if len(res) == 0 {
		msg := fmt.Sprintf("Proxmox returned no guests to %s, so it lacks permission to see them (VM.Audit)", who)
		if auth.APIToken != "" {
			msg += ". Usually the token was created with Privilege Separation ticked: in Proxmox, edit it under " +
				"Datacenter → Permissions → API Tokens and untick it, or grant the token permissions"
		}
		return errors.New(msg)
	}
	if job.All {
		return fmt.Errorf("no guests on nodes with Pylon to back up (this node is %s; add agents under System → Nodes for the others)", local)
	}
	var problems []string
	for _, id := range job.VMIDs {
		found := false
		for _, g := range res {
			if g.VMID != id {
				continue
			}
			found = true
			switch {
			case g.Template == 1:
				problems = append(problems, fmt.Sprintf("guest %d is a template, which isn't backed up", id))
			default:
				problems = append(problems, fmt.Sprintf("guest %d is excluded in this job", id))
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("guest %d doesn't exist, or %s can't see it", id, who))
		}
	}
	return errors.New(strings.Join(problems, "; "))
}

func noPylonError(node string) error {
	return fmt.Errorf("no Pylon on node %s: add an agent for it under System → Nodes", node)
}

func (r *Runner) runJob(ctx context.Context, run *Run, job config.Job, target config.Target, store *s3store.Store, auth pve.Auth, pc config.PVE) error {
	run.logf("Job %q → %s", job.Name, target.Where())
	if len(job.Options) > 0 {
		run.logf("vzdump options: %s", strings.Join(optionArgs(job.Options), " "))
	}
	guests, skipped, err := r.guests(ctx, job, auth, pc.Node)
	if err != nil {
		return err
	}
	for _, node := range sortedKeys(skipped) {
		run.logf("Skipping %d guest(s) on %s: no Pylon there. Add an agent under System → Nodes to back them up.", skipped[node], node)
	}
	run.mu.Lock()
	for _, g := range guests {
		run.Guests = append(run.Guests, &GuestResult{VMID: g.VMID, Type: g.Type, Name: g.Name, Node: g.Node, Status: "queued"})
	}
	run.mu.Unlock()
	r.save()

	// Each node backs up its own guests one at a time; nodes work in parallel.
	byNode := map[string][]*GuestResult{}
	for _, gr := range run.Guests {
		byNode[gr.Node] = append(byNode[gr.Node], gr)
	}
	var wg sync.WaitGroup
	for node, list := range byNode {
		ex := r.executor(node)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, gr := range list {
				switch {
				case ctx.Err() != nil:
					run.update(func() { gr.Status, gr.Error = "skipped", "cancelled" })
				case ex == nil:
					err := noPylonError(node)
					run.update(func() { gr.Status, gr.Error = "error", err.Error() })
					run.logf("✗ %d %s: %v", gr.VMID, gr.Name, err)
				default:
					r.backupGuest(ctx, run, gr, job, target, ex)
				}
				r.save()
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return errors.New("cancelled")
	}
	// Check each new archive before pruning, so a backup that fails its
	// check never causes an older, good one to be deleted.
	if job.VerifyAfter {
		k := VerifyKey{Passphrase: job.EncryptPassphrase}
		for _, gr := range run.Guests {
			if gr.Status == "ok" && ctx.Err() == nil {
				r.verifyGuest(ctx, run, gr, target.ID, store, k, true)
				r.save()
			}
		}
	}
	if !job.Retention.Empty() {
		r.prune(ctx, run, job, store)
	}
	return nil
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *Runner) backupGuest(ctx context.Context, run *Run, gr *GuestResult, job config.Job, target config.Target, ex Executor) {
	start := time.Now()
	run.update(func() { gr.Status = "running" })
	spec := BackupSpec{Node: gr.Node, VMID: gr.VMID, Type: gr.Type, Name: gr.Name, JobName: job.Name, Notes: job.Notes,
		Target: target, Mode: job.Mode, Compress: job.Compress, Options: job.Options, BandwidthMBps: job.BandwidthMBps, NoSuccessEmail: job.NoSuccessEmail,
		EncryptRecipient: job.EncryptRecipient, EncryptPassphrase: job.EncryptPassphrase}
	res, err := ex.Backup(ctx, spec, runEvents{run, gr})
	if err != nil {
		run.update(func() {
			gr.Status, gr.Error = "error", err.Error()
			gr.Duration = time.Since(start).Seconds()
		})
		run.logf("✗ %d %s: %v", gr.VMID, gr.Name, err)
		return
	}
	run.update(func() {
		gr.Status, gr.Bytes, gr.Key, gr.Duration = "ok", res.Bytes, res.Key, res.Duration
	})
}

func formatFor(typ, compress string) string {
	base := "vma"
	if typ == "lxc" {
		base = "tar"
	}
	switch compress {
	case "zstd", "":
		return base + ".zst"
	case "gzip":
		return base + ".gz"
	case "lzo":
		return base + ".lzo"
	default:
		return base
	}
}

func recipient(job config.Job) (age.Recipient, string, error) {
	switch {
	case job.EncryptRecipient != "":
		rc, err := age.ParseX25519Recipient(strings.TrimSpace(job.EncryptRecipient))
		return rc, "age-x25519", err
	case job.EncryptPassphrase != "":
		rc, err := age.NewScryptRecipient(job.EncryptPassphrase)
		return rc, "age-scrypt", err
	}
	return nil, "", nil
}

// prune applies retention per guest across every node's folder in the
// bucket, so a guest that migrated keeps one history.
func (r *Runner) prune(ctx context.Context, run *Run, job config.Job, store *s3store.Store) {
	all, err := store.List(ctx, "")
	if err != nil {
		run.logf("prune: cannot list bucket: %v", err)
		return
	}
	for _, gr := range run.Guests {
		if gr.Status != "ok" { // never prune a guest whose newest backup failed
			continue
		}
		var mine []s3store.Backup
		for _, b := range all {
			if b.VMID == gr.VMID && b.Type == gr.Type {
				mine = append(mine, b)
			}
		}
		_, remove := Prune(mine, job.Retention, time.Local)
		for _, b := range remove {
			if err := store.Delete(ctx, b.Key); err != nil {
				run.logf("prune %s: %v", b.Key, err)
				continue
			}
			run.update(func() { gr.Pruned++ })
			run.logf("  pruned %s", b.Key)
		}
	}
}

// ---- restore ----

type RestoreOptions struct {
	TargetID   string `json:"targetId"`
	Key        string `json:"key"`
	VMID       int    `json:"vmid"`           // 0 = original
	Node       string `json:"node,omitempty"` // where to restore; "" = this node
	Storage    string `json:"storage"`        // where disks go; "" = as in backup
	Force      bool   `json:"force"`          // overwrite existing guest
	Start      bool   `json:"start"`
	Unique     bool   `json:"unique"`               // new MAC addresses (qemu)
	Identity   string `json:"identity,omitempty"`   // AGE-SECRET-KEY-1...
	Passphrase string `json:"passphrase,omitempty"` // for passphrase-encrypted backups
}

func (r *Runner) StartRestore(o RestoreOptions, auth pve.Auth, user string) (string, error) {
	cfg := r.Cfg.Get()
	target, ok := cfg.Target(o.TargetID)
	if !ok {
		return "", errors.New("target not found")
	}
	b, ok := s3store.ParseKey(o.Key)
	if !ok {
		return "", errors.New("not a backup archive")
	}
	if b.Encrypted && o.Identity == "" && o.Passphrase == "" {
		return "", errors.New("this backup is encrypted: give the age identity or passphrase")
	}
	if o.VMID == 0 {
		o.VMID = b.VMID
	}
	if o.Node == "" {
		o.Node = cfg.PVE.Node
	}
	ex := r.executor(o.Node)
	if ex == nil {
		return "", noPylonError(o.Node)
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "restore", JobName: fmt.Sprintf("Restore %d → %d", b.VMID, o.VMID),
		TargetID: target.ID, Trigger: "manual", User: user, Started: time.Now(), Status: "running", cancel: cancel,
		Guests: []*GuestResult{{VMID: o.VMID, Type: b.Type, Node: o.Node, Status: "running", Key: o.Key}}}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		gr := run.Guests[0]
		start := time.Now()
		err := r.checkRestoreTarget(ctx, auth, o)
		if err == nil {
			err = ex.Restore(ctx, RestoreSpec{RunID: run.ID, Node: o.Node, Opts: o, Target: target, Auth: auth}, runEvents{run, gr})
		}
		run.update(func() {
			gr.Status = "ok"
			if err != nil {
				gr.Status, gr.Error = "error", err.Error()
			}
			gr.Bytes = gr.bytes.Load()
			gr.Duration = time.Since(start).Seconds()
		})
		if err != nil {
			run.logf("ERROR: %v", err)
		}
	}()
	return run.ID, nil
}

// checkRestoreTarget fails fast, before downloading gigabytes, if the guest
// ID is taken anywhere in the cluster (IDs are cluster-wide), or if an
// overwrite targets a guest that lives on another node.
func (r *Runner) checkRestoreTarget(ctx context.Context, auth pve.Auth, o RestoreOptions) error {
	res, err := r.PVE.Resources(ctx, auth, "vm")
	if err != nil {
		return nil // let Proxmox decide
	}
	for _, g := range res {
		if g.VMID != o.VMID {
			continue
		}
		if !o.Force {
			return fmt.Errorf("guest %d already exists (on %s): choose another VMID or tick overwrite", o.VMID, g.Node)
		}
		if g.Node != o.Node {
			return fmt.Errorf("guest %d is on node %s, so it can only be overwritten there: restore to %s, or choose another VMID", o.VMID, g.Node, g.Node)
		}
	}
	return nil
}

// ---- helpers ----

// vzdump puts the whole failing shell pipeline in its error ("command 'set -o
// pipefail && lxc-usernsexec … tar … | zstd …' failed: exit code 2"). The full
// text stays in the run log; the guest's error keeps just the shape of it.
func shortenVzdumpError(msg string) string {
	if i := strings.Index(msg, "command '"); i >= 0 {
		if j := strings.LastIndex(msg, "' failed"); j > i {
			cmd := msg[i+len("command '") : j]
			tool := "command"
			for _, t := range []string{"tar", "vma", "qemu", "rsync", "zstd", "gzip", "pigz", "lzop"} {
				if strings.Contains(" "+cmd, " "+t+" ") {
					tool = t
					break
				}
			}
			msg = msg[:i] + tool + " command failed" + msg[j+len("' failed"):]
		}
	}
	return msg
}

type countingReader struct {
	r   io.Reader
	add func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.add(int64(n))
	}
	return n, err
}

type limiter struct {
	r     io.Reader
	rate  int64 // bytes/s
	start time.Time
	sent  int64
}

func newLimiter(r io.Reader, rate int64) *limiter {
	return &limiter{r: r, rate: rate, start: time.Now()}
}

func (l *limiter) Read(p []byte) (int, error) {
	if int64(len(p)) > l.rate/10 {
		p = p[:max(l.rate/10, 1)]
	}
	n, err := l.r.Read(p)
	l.sent += int64(n)
	want := time.Duration(float64(l.sent) / float64(l.rate) * float64(time.Second))
	if d := want - time.Since(l.start); d > 0 {
		time.Sleep(d)
	}
	return n, err
}

func HumanBytes(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(u), 0
	for m := n / u; m >= u; m /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
