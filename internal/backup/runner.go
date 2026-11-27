// Package backup runs backup and restore jobs: vzdump streams straight into an
// S3 multipart upload (optionally age-encrypted on the way), so a backup never
// needs local disk space the size of the guest.
package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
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
	VMID     int     `json:"vmid"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Status   string  `json:"status"` // queued | running | ok | error | skipped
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
		gc := &GuestResult{VMID: g.VMID, Type: g.Type, Name: g.Name, Status: g.Status, Error: g.Error,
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

	mu     sync.Mutex
	runs   []*Run
	saveMu sync.Mutex // serialises writes of runs.json
	active sync.Mutex // one vzdump job at a time on this node
}

func NewRunner(cfg *config.Store, client *pve.Client, dataDir string) *Runner {
	r := &Runner{Cfg: cfg, PVE: client, DataDir: dataDir}
	r.load()
	r.cleanupLeftovers()
	return r
}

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
		if !r.active.TryLock() {
			run.logf("Waiting for another backup on this node to finish…")
			r.active.Lock()
		}
		defer r.active.Unlock()
		if err := r.runJob(ctx, run, job, target, store, auth, cfg.PVE); err != nil {
			run.logf("ERROR: %v", err)
			run.update(func() { run.Status = "error" })
		}
	}()
	return run.ID, nil
}

func (r *Runner) guests(ctx context.Context, job config.Job, auth pve.Auth, node string) ([]pve.Resource, error) {
	res, err := r.PVE.Resources(ctx, auth, "vm")
	if err != nil {
		return nil, fmt.Errorf("list guests: %w", err)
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
	for _, g := range res {
		if g.Node != node || g.Template == 1 || excl[g.VMID] {
			continue
		}
		if job.All || want[g.VMID] {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VMID < out[j].VMID })
	if len(out) == 0 {
		return nil, noGuestsError(res, job, auth, node)
	}
	return out, nil
}

// noGuestsError explains why a job matched nothing, which is almost always
// one of: the credentials can't see any guests (an API token with Privilege
// Separation on), the guest lives on another node, or it no longer exists.
func noGuestsError(res []pve.Resource, job config.Job, auth pve.Auth, node string) error {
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
		return fmt.Errorf("no guests on node %s to back up (Pylon backs up guests on the node it runs on)", node)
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
			case g.Node != node:
				problems = append(problems, fmt.Sprintf("guest %d is on node %s; Pylon on %s only backs up its own guests (install Pylon on %s too)", id, g.Node, node, g.Node))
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

func (r *Runner) runJob(ctx context.Context, run *Run, job config.Job, target config.Target, store *s3store.Store, auth pve.Auth, pc config.PVE) error {
	run.logf("Job %q → s3://%s/%s (%s)", job.Name, target.Bucket, strings.Trim(target.Prefix, "/"), target.Endpoint)
	if len(job.Options) > 0 {
		run.logf("vzdump options: %s", strings.Join(optionArgs(job.Options), " "))
	}
	guests, err := r.guests(ctx, job, auth, pc.Node)
	if err != nil {
		return err
	}
	if len(guests) == 0 {
		return fmt.Errorf("no matching guests on node %s", pc.Node)
	}
	run.mu.Lock()
	for _, g := range guests {
		run.Guests = append(run.Guests, &GuestResult{VMID: g.VMID, Type: g.Type, Name: g.Name, Status: "queued"})
	}
	run.mu.Unlock()
	r.save()

	for _, gr := range run.Guests {
		if ctx.Err() != nil {
			run.update(func() { gr.Status, gr.Error = "skipped", "cancelled" })
			continue
		}
		r.backupGuest(ctx, run, gr, job, store, pc)
		r.save()
	}
	if ctx.Err() != nil {
		return errors.New("cancelled")
	}
	if !job.Retention.Empty() {
		r.prune(ctx, run, job, store, pc.Node)
	}
	return nil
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

func (r *Runner) backupGuest(ctx context.Context, run *Run, gr *GuestResult, job config.Job, store *s3store.Store, pc config.PVE) {
	start := time.Now()
	run.update(func() { gr.Status = "running" })
	fail := func(err error) {
		run.update(func() {
			gr.Status, gr.Error = "error", err.Error()
			gr.Duration = time.Since(start).Seconds()
		})
		run.logf("✗ %d %s: %v", gr.VMID, gr.Name, err)
	}
	rc, encName, err := recipient(job)
	if err != nil {
		fail(fmt.Errorf("encryption key: %w", err))
		return
	}
	key := s3store.ArchiveKey(pc.Node, gr.Type, gr.VMID, start, formatFor(gr.Type, job.Compress), rc != nil)
	run.logf("▶ %d %s (%s) → %s", gr.VMID, gr.Name, gr.Type, key)

	mode := job.Mode
	if mode == "" {
		mode = "snapshot"
	}
	compress := job.Compress
	if compress == "" {
		compress = "zstd"
	}
	argv := strings.Fields(pc.VzdumpPath)
	if len(argv) == 0 {
		argv = []string{"vzdump"}
	}
	// --dumpdir stops vzdump from resolving a default storage ("local") and
	// failing when that storage isn't configured for backups. Nothing is written
	// there with --stdout except temporary files some modes need.
	dumpdir, err := r.vzdumpTmp()
	if err != nil {
		fail(err)
		return
	}
	args := append(argv[1:], strconv.Itoa(gr.VMID), "--stdout", "--mode", mode, "--compress", compress, "--dumpdir", dumpdir)
	if compress == "zstd" && !hasOption(job.Options, "zstd") {
		args = append(args, "--zstd", "0") // 0 = half the cores
	}
	args = append(args, optionArgs(job.Options)...)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail(err)
		return
	}
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		fail(fmt.Errorf("start vzdump: %w", err))
		return
	}
	var logWG sync.WaitGroup
	var lastErr, lastLine string // for a useful error message if vzdump fails
	logWG.Add(1)
	go func() {
		defer logWG.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			run.logf("   %s", line)
			t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "INFO:"))
			if t == "" {
				continue
			}
			lastLine = t
			if strings.HasPrefix(strings.TrimSpace(line), "ERROR") || strings.Contains(t, "can't") || strings.Contains(t, "could not") {
				lastErr = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "ERROR:"))
			}
		}
	}()

	// vzdump stdout → [age] → pipe → sha256 + counter + rate limit → S3 multipart
	pr, pw := io.Pipe()
	go func() {
		var w io.WriteCloser = pw
		var enc io.WriteCloser
		if rc != nil {
			e, err := age.Encrypt(pw, rc)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			enc, w = e, e
		}
		_, cpErr := io.Copy(w, stdout)
		if enc != nil && cpErr == nil {
			cpErr = enc.Close()
		}
		logWG.Wait()
		waitErr := cmd.Wait()
		switch {
		case cpErr != nil:
			pw.CloseWithError(cpErr)
		case waitErr != nil:
			why := lastErr
			if why == "" {
				why = lastLine
			}
			if why != "" {
				pw.CloseWithError(fmt.Errorf("vzdump failed: %s (%v)", shortenVzdumpError(why), waitErr))
			} else {
				pw.CloseWithError(fmt.Errorf("vzdump failed: %w", waitErr))
			}
		default:
			pw.Close()
		}
	}()

	h := sha256.New()
	var src io.Reader = io.TeeReader(pr, h)
	src = &countingReader{r: src, n: &gr.bytes}
	if job.BandwidthMBps > 0 {
		src = newLimiter(src, int64(job.BandwidthMBps)<<20)
	}
	size, err := store.Upload(cctx, key, src)
	if err != nil {
		cancel() // stop vzdump if the upload failed first
		_ = pr.CloseWithError(err)
		fail(err)
		return
	}
	dur := time.Since(start).Seconds()
	run.update(func() { gr.Bytes, gr.Key, gr.Duration = size, key, dur })
	m := s3store.Manifest{Key: key, SHA256: hex.EncodeToString(h.Sum(nil)), Size: size, GuestName: gr.Name,
		Notes: job.Notes, Job: job.Name, Node: pc.Node, Encryption: encName, Created: start.UTC(),
		Duration: dur, Pylon: Version}
	if err := store.PutManifest(ctx, m); err != nil {
		run.logf("   warning: manifest not written: %v", err)
	}
	run.update(func() { gr.Status = "ok" })
	run.logf("✓ %d %s: %s in %s (%s/s)", gr.VMID, gr.Name, HumanBytes(size), time.Since(start).Round(time.Second),
		HumanBytes(int64(float64(size)/max(dur, 0.001))))
}

func (r *Runner) prune(ctx context.Context, run *Run, job config.Job, store *s3store.Store, node string) {
	all, err := store.List(ctx, node)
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
	VMID       int    `json:"vmid"`    // 0 = original
	Storage    string `json:"storage"` // where disks go; "" = as in backup
	Force      bool   `json:"force"`   // overwrite existing guest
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
	store, err := s3store.New(target)
	if err != nil {
		return "", err
	}
	if o.VMID == 0 {
		o.VMID = b.VMID
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "restore", JobName: fmt.Sprintf("Restore %d → %d", b.VMID, o.VMID),
		TargetID: target.ID, Trigger: "manual", User: user, Started: time.Now(), Status: "running", cancel: cancel,
		Guests: []*GuestResult{{VMID: o.VMID, Type: b.Type, Status: "running", Key: o.Key}}}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		gr := run.Guests[0]
		start := time.Now()
		err := r.restore(ctx, run, gr, b, o, store, auth, cfg.PVE)
		run.update(func() {
			gr.Status = "ok"
			if err != nil {
				gr.Status, gr.Error = "error", err.Error()
			}
			gr.Duration = time.Since(start).Seconds()
		})
		if err != nil {
			run.logf("ERROR: %v", err)
		}
	}()
	return run.ID, nil
}

func (r *Runner) restore(ctx context.Context, run *Run, gr *GuestResult, b s3store.Backup, o RestoreOptions,
	store *s3store.Store, auth pve.Auth, pc config.PVE) error {
	// Fail fast before downloading gigabytes if the VMID is taken.
	if !o.Force {
		var st map[string]any
		err := r.PVE.Do(ctx, auth, "GET", fmt.Sprintf("/nodes/%s/%s/%d/status/current", pc.Node, b.Type, o.VMID), nil, &st)
		if err == nil {
			return fmt.Errorf("guest %d already exists: choose another VMID or tick overwrite", o.VMID)
		}
	}
	obj, size, err := store.Open(ctx, o.Key)
	if err != nil {
		return err
	}
	defer obj.Close()
	run.logf("Downloading %s (%s)", o.Key, HumanBytes(size))

	var src io.Reader = &countingReader{r: obj, n: &gr.bytes}
	if b.Encrypted {
		var id age.Identity
		if o.Identity != "" {
			id, err = age.ParseX25519Identity(strings.TrimSpace(o.Identity))
		} else {
			id, err = age.NewScryptIdentity(o.Passphrase)
		}
		if err != nil {
			return fmt.Errorf("decryption key: %w", err)
		}
		src, err = age.Decrypt(src, id)
		if err != nil {
			return fmt.Errorf("cannot decrypt (wrong key?): %w", err)
		}
		run.logf("Decrypting with age")
	}
	stageStorage, stageDir, err := r.stagingArea(ctx, auth, pc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}
	name := stagedName(filepath.Base(o.Key), run.ID)
	local := filepath.Join(stageDir, name)
	// Record the file before creating it, so a crash mid-restore can't leave
	// an untracked copy behind; cleanupLeftovers removes it on next start.
	if err := r.trackStaged(run.ID, local); err != nil {
		return fmt.Errorf("stage archive: %w", err)
	}
	defer r.untrackStaged(run.ID)
	f, err := os.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("stage archive: %w", err)
	}
	defer os.Remove(local)
	if _, err := io.Copy(f, src); err != nil {
		f.Close()
		return fmt.Errorf("download: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	run.update(func() { gr.Bytes = size })
	run.logf("Staged at %s, handing to Proxmox", local)

	volid := stageStorage + ":backup/" + name
	p := map[string]string{"vmid": strconv.Itoa(o.VMID)}
	var path string
	if b.Type == "qemu" {
		path = "/nodes/" + pc.Node + "/qemu"
		p["archive"] = volid
		if o.Unique {
			p["unique"] = "1"
		}
	} else {
		path = "/nodes/" + pc.Node + "/lxc"
		p["ostemplate"] = volid
		p["restore"] = "1"
		if o.Unique {
			p["unique"] = "1"
		}
	}
	if o.Storage != "" {
		p["storage"] = o.Storage
	}
	if o.Force {
		p["force"] = "1"
	}
	if o.Start {
		p["start"] = "1"
	}
	form := make(map[string][]string, len(p))
	for k, v := range p {
		form[k] = []string{v}
	}
	var upid string
	if err := r.PVE.Do(ctx, auth, "POST", path, form, &upid); err != nil {
		return err
	}
	run.logf("Proxmox task %s", upid)
	if err := r.PVE.WaitTask(ctx, auth, pc.Node, upid); err != nil {
		return err
	}
	run.logf("✓ Restored as %d", o.VMID)
	return nil
}

// vzdumpTmp returns vzdump's working directory. Backups of unprivileged
// containers run tar as the container's mapped root (e.g. uid 100000), which
// must be able to reach the temp dir vzdump creates in here, so every parent
// needs execute permission for others. The data dir is 0711 (passable, not
// listable); this dir is 0755 like /var/lib/vz/dump. Modes are set explicitly
// because older Pylon versions created both as 0700.
func (r *Runner) vzdumpTmp() (string, error) {
	dir := filepath.Join(r.DataDir, "vzdump-tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(r.DataDir, 0o711); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o755)
}

// ---- restore staging files ----

// stagedMarker is in the name of every file Pylon stages for a restore, so
// clean-up can never touch a backup vzdump or a person put in the same folder.
const stagedMarker = "-pylon-restore-"

// stagedName turns an archive name like vzdump-qemu-101-2026_11_27-02_30_00.vma.zst[.age]
// into vzdump-qemu-101-2026_11_27-02_30_00-pylon-restore-<run>.vma.zst. Proxmox
// only needs the "vzdump-<type>-<vmid>-" prefix and the format extension.
func stagedName(archive, runID string) string {
	name := strings.TrimSuffix(archive, ".age")
	for _, ext := range []string{".vma", ".tar", ".tgz"} {
		if i := strings.LastIndex(name, ext); i > 0 {
			return name[:i] + stagedMarker + runID + name[i:]
		}
	}
	return name + stagedMarker + runID
}

func (r *Runner) stagingDir() string { return filepath.Join(r.DataDir, "restores-in-progress") }

func (r *Runner) trackStaged(runID, path string) error {
	if err := os.MkdirAll(r.stagingDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.stagingDir(), runID), []byte(path), 0o600)
}

func (r *Runner) untrackStaged(runID string) {
	_ = os.Remove(filepath.Join(r.stagingDir(), runID))
}

// cleanupLeftovers runs at start-up, when no backup or restore can be running.
// It deletes archives staged by restores that were interrupted (Pylon killed or
// the node rebooted mid-restore) and anything left in vzdump's temp dir.
func (r *Runner) cleanupLeftovers() {
	entries, _ := os.ReadDir(r.stagingDir())
	for _, e := range entries {
		marker := filepath.Join(r.stagingDir(), e.Name())
		b, err := os.ReadFile(marker)
		if err == nil {
			path := strings.TrimSpace(string(b))
			// Only ever delete a file Pylon named itself.
			if filepath.IsAbs(path) && strings.Contains(filepath.Base(path), stagedMarker) {
				if err := os.Remove(path); err == nil {
					log.Printf("removed archive left by an interrupted restore: %s", path)
				}
			}
		}
		_ = os.Remove(marker)
	}
	tmp := filepath.Join(r.DataDir, "vzdump-tmp")
	leftovers, _ := os.ReadDir(tmp)
	for _, e := range leftovers {
		_ = os.RemoveAll(filepath.Join(tmp, e.Name()))
	}
	if len(leftovers) > 0 {
		log.Printf("removed %d leftover item(s) from %s", len(leftovers), tmp)
	}
}

// stagingArea picks where a restore downloads its archive: a storage on this
// node that accepts backups (so PVE can restore from "<storage>:backup/<file>")
// and has a local path. Order: the configured storage, node-local ones, then
// shared ones. Falls back to the configured dump dir if the API can't be asked.
func (r *Runner) stagingArea(ctx context.Context, auth pve.Auth, pc config.PVE) (storage, dir string, err error) {
	var list []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Shared  int    `json:"shared"`
	}
	q := url.Values{"content": {"backup"}, "enabled": {"1"}}
	if err := r.PVE.Do(ctx, auth, "GET", "/nodes/"+pc.Node+"/storage", q, &list); err != nil {
		return pc.DumpStorage, pc.DumpDir, nil
	}
	if len(list) == 0 {
		return "", "", fmt.Errorf("no storage on %s accepts backups, so Proxmox has nowhere to restore from. "+
			"In Proxmox, open Datacenter → Storage → local → Edit and add \"VZDump backup file\" to Content "+
			"(Pylon only uses it to stage the archive during a restore)", pc.Node)
	}
	sort.SliceStable(list, func(i, j int) bool {
		rank := func(k int) int {
			switch {
			case list[k].Storage == pc.DumpStorage:
				return 0
			case list[k].Shared == 0:
				return 1
			}
			return 2
		}
		return rank(i) < rank(j)
	})
	var names []string
	for _, s := range list {
		names = append(names, s.Storage)
		var sc struct {
			Path string `json:"path"`
		}
		if err := r.PVE.Do(ctx, auth, "GET", "/storage/"+s.Storage, nil, &sc); err == nil && sc.Path != "" {
			return s.Storage, filepath.Join(sc.Path, "dump"), nil
		}
		if s.Storage == pc.DumpStorage && pc.DumpDir != "" { // can't read storage config: trust settings
			return s.Storage, pc.DumpDir, nil
		}
	}
	return "", "", fmt.Errorf("the backup storages on %s (%s) have no local directory to stage the archive in "+
		"(e.g. Proxmox Backup Server storage). Add \"VZDump backup file\" to a directory storage such as local",
		pc.Node, strings.Join(names, ", "))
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
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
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
