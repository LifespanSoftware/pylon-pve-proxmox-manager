package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"syscall"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// An Executor does the work that has to happen on the node a guest lives on:
// vzdump streamed into S3, or an archive downloaded, staged and handed to
// Proxmox. The Runner decides what to do and records it; an Executor does it.
// LocalExecutor works on this node. The agent package forwards tasks to a
// Pylon agent on another node, which runs them with its own LocalExecutor.
type Executor interface {
	Backup(ctx context.Context, spec BackupSpec, ev Events) (BackupResult, error)
	Restore(ctx context.Context, spec RestoreSpec, ev Events) error
	Library(ctx context.Context, spec LibrarySpec, ev Events) (LibraryResult, error)
	HostConfig(ctx context.Context, spec HostSpec, ev Events) (HostResult, error)
}

// Events receives what an executor reports while it works.
type Events interface {
	Logf(format string, a ...any)
	AddBytes(n int64) // bytes transferred so far grow by n
}

// BackupSpec is everything needed to back up one guest. It is sent to agents
// as JSON, so it carries the target's keys and the job's encryption settings.
type BackupSpec struct {
	Node          string                `json:"node"`
	VMID          int                   `json:"vmid"`
	Type          string                `json:"type"`
	Name          string                `json:"name"`
	JobName       string                `json:"jobName"`
	Notes         string                `json:"notes,omitempty"`
	Target        config.Target         `json:"target"`
	Mode          string                `json:"mode,omitempty"`
	Compress      string                `json:"compress,omitempty"`
	Options       []config.VzdumpOption `json:"options,omitempty"`
	BandwidthMBps int                   `json:"bandwidthMBps,omitempty"`
	// NoSuccessEmail: see config.Job.
	NoSuccessEmail bool `json:"noSuccessEmail,omitempty"`
	// Encryption: an age public key or a passphrase, never a private key.
	EncryptRecipient  string `json:"encryptRecipient,omitempty"`
	EncryptPassphrase string `json:"encryptPassphrase,omitempty"`
}

type BackupResult struct {
	Key      string  `json:"key"`
	Bytes    int64   `json:"bytes"`
	SHA256   string  `json:"sha256"`
	Duration float64 `json:"durationSeconds"`
}

// RestoreSpec is everything needed to restore one archive on a node.
type RestoreSpec struct {
	RunID  string         `json:"runId"`
	Node   string         `json:"node"`
	Opts   RestoreOptions `json:"opts"` // may hold the decryption key
	Target config.Target  `json:"target"`
	// Auth is used for the Proxmox API calls of the restore (find a staging
	// storage, start qmrestore / pct restore, wait for it).
	Auth pve.Auth `json:"auth"`
}

func (s BackupSpec) job() config.Job {
	return config.Job{Name: s.JobName, Notes: s.Notes, TargetID: s.Target.ID, Mode: s.Mode, Compress: s.Compress,
		Options: s.Options, BandwidthMBps: s.BandwidthMBps, NoSuccessEmail: s.NoSuccessEmail, EncryptRecipient: s.EncryptRecipient, EncryptPassphrase: s.EncryptPassphrase}
}

// LocalExecutor runs vzdump and restores on the node it runs on.
type LocalExecutor struct {
	PVE     *pve.Client
	DataDir string
	// Conf returns this node's settings (node name, vzdump path, fallback
	// staging storage). A function so the hub sees Settings changes.
	Conf func() config.PVE
	// HostRoot is where host config copies read files from: "" (or "/") on a
	// real node; a scratch folder in tests and demo mode.
	HostRoot string

	active sync.Mutex // one vzdump at a time on this node
}

// Backup streams vzdump → [age] → S3 multipart, then writes the manifest.
func (x *LocalExecutor) Backup(ctx context.Context, spec BackupSpec, ev Events) (BackupResult, error) {
	pc := x.Conf()
	if !x.active.TryLock() {
		ev.Logf("Waiting for another backup on %s to finish…", pc.Node)
		x.active.Lock()
	}
	defer x.active.Unlock()

	start := time.Now()
	job := spec.job()
	rc, encName, err := recipient(job)
	if err != nil {
		return BackupResult{}, fmt.Errorf("encryption key: %w", err)
	}
	store, err := s3store.New(spec.Target)
	if err != nil {
		return BackupResult{}, err
	}
	key := s3store.ArchiveKey(pc.Node, spec.Type, spec.VMID, start, formatFor(spec.Type, job.Compress), rc != nil)
	ev.Logf("▶ %d %s (%s) on %s → %s", spec.VMID, spec.Name, spec.Type, pc.Node, key)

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
	dumpdir, err := x.vzdumpTmp()
	if err != nil {
		return BackupResult{}, err
	}
	args := append(argv[1:], strconv.Itoa(spec.VMID), "--stdout", "--mode", mode, "--compress", compress, "--dumpdir", dumpdir)
	if compress == "zstd" && !hasOption(job.Options, "zstd") {
		args = append(args, "--zstd", "0") // 0 = half the cores
	}
	args = append(args, optionArgs(job.Options)...)
	args = append(args, mailArgs(job)...)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], args...)
	// vzdump runs tar, vma and compressors as children. On cancel, signal the
	// whole group (SIGTERM lets vzdump clean up its snapshot), and stop
	// waiting for the pipes if a child still holds them after WaitDelay.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return BackupResult{}, err
	}
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return BackupResult{}, fmt.Errorf("start vzdump: %w", err)
	}
	var logWG sync.WaitGroup
	var lastErr, lastLine string // for a useful error message if vzdump fails
	logWG.Add(1)
	go func() {
		defer logWG.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			ev.Logf("   %s", line)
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

	go func() { // a cancelled upload mustn't wait for vzdump to go quiet
		<-cctx.Done()
		_ = pr.CloseWithError(context.Cause(cctx))
	}()
	h := sha256.New()
	var src io.Reader = io.TeeReader(pr, h)
	src = &countingReader{r: src, add: ev.AddBytes}
	if job.BandwidthMBps > 0 {
		src = newLimiter(src, int64(job.BandwidthMBps)<<20)
	}
	size, err := store.Upload(cctx, key, src)
	if err != nil {
		cancel() // stop vzdump if the upload failed first
		_ = pr.CloseWithError(err)
		return BackupResult{}, err
	}
	dur := time.Since(start).Seconds()
	res := BackupResult{Key: key, Bytes: size, SHA256: hex.EncodeToString(h.Sum(nil)), Duration: dur}
	m := s3store.Manifest{Key: key, SHA256: res.SHA256, Size: size, GuestName: spec.Name,
		Notes: job.Notes, Job: job.Name, Node: pc.Node, Encryption: encName, Created: start.UTC(),
		Duration: dur, Pylon: Version}
	if err := store.PutManifest(ctx, m); err != nil {
		ev.Logf("   warning: manifest not written: %v", err)
	}
	ev.Logf("✓ %d %s: %s in %s (%s/s)", spec.VMID, spec.Name, HumanBytes(size), time.Since(start).Round(time.Second),
		HumanBytes(int64(float64(size)/max(dur, 0.001))))
	return res, nil
}

// Restore downloads (and decrypts) the archive into a backup storage on this
// node, then asks Proxmox to restore it there.
func (x *LocalExecutor) Restore(ctx context.Context, spec RestoreSpec, ev Events) error {
	pc := x.Conf()
	o, auth := spec.Opts, spec.Auth
	b, ok := s3store.ParseKey(o.Key)
	if !ok {
		return errors.New("not a backup archive")
	}
	store, err := s3store.New(spec.Target)
	if err != nil {
		return err
	}
	obj, size, err := store.Open(ctx, o.Key)
	if err != nil {
		return err
	}
	defer obj.Close()
	ev.Logf("Downloading %s (%s) to %s", o.Key, HumanBytes(size), pc.Node)

	var src io.Reader = &countingReader{r: obj, add: ev.AddBytes}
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
		ev.Logf("Decrypting with age")
	}
	stageStorage, stageDir, err := x.stagingArea(ctx, auth, pc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}
	name := stagedName(filepath.Base(o.Key), spec.RunID)
	local := filepath.Join(stageDir, name)
	// Record the file before creating it, so a crash mid-restore can't leave
	// an untracked copy behind; CleanupLeftovers removes it on next start.
	if err := x.trackStaged(spec.RunID, local); err != nil {
		return fmt.Errorf("stage archive: %w", err)
	}
	defer x.untrackStaged(spec.RunID)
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
	ev.Logf("Staged at %s, handing to Proxmox", local)

	volid := stageStorage + ":backup/" + name
	p := url.Values{"vmid": {strconv.Itoa(o.VMID)}}
	var path string
	if b.Type == "qemu" {
		path = "/nodes/" + pc.Node + "/qemu"
		p.Set("archive", volid)
	} else {
		path = "/nodes/" + pc.Node + "/lxc"
		p.Set("ostemplate", volid)
		p.Set("restore", "1")
	}
	if o.Unique {
		p.Set("unique", "1")
	}
	if o.Storage != "" {
		p.Set("storage", o.Storage)
	}
	if o.Force {
		p.Set("force", "1")
	}
	if o.Start {
		p.Set("start", "1")
	}
	var upid string
	if err := x.PVE.Do(ctx, auth, "POST", path, p, &upid); err != nil {
		return err
	}
	ev.Logf("Proxmox task %s", upid)
	if err := x.PVE.WaitTask(ctx, auth, pc.Node, upid); err != nil {
		return err
	}
	ev.Logf("✓ Restored as %d on %s", o.VMID, pc.Node)
	return nil
}

// vzdumpTmp returns vzdump's working directory. Backups of unprivileged
// containers run tar as the container's mapped root (e.g. uid 100000), which
// must be able to reach the temp dir vzdump creates in here, so every parent
// needs execute permission for others. The data dir is 0711 (passable, not
// listable); this dir is 0755 like /var/lib/vz/dump. Modes are set explicitly
// because older Pylon versions created both as 0700.
func (x *LocalExecutor) vzdumpTmp() (string, error) {
	dir := filepath.Join(x.DataDir, "vzdump-tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(x.DataDir, 0o711); err != nil {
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

func (x *LocalExecutor) stagingDir() string { return filepath.Join(x.DataDir, "restores-in-progress") }

func (x *LocalExecutor) trackStaged(runID, path string) error {
	if err := os.MkdirAll(x.stagingDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(x.stagingDir(), runID), []byte(path), 0o600)
}

func (x *LocalExecutor) untrackStaged(runID string) {
	_ = os.Remove(filepath.Join(x.stagingDir(), runID))
}

// CleanupLeftovers runs at start-up, when no backup or restore can be running.
// It deletes archives staged by restores that were interrupted (Pylon killed or
// the node rebooted mid-restore) and anything left in vzdump's temp dir.
func (x *LocalExecutor) CleanupLeftovers() {
	entries, _ := os.ReadDir(x.stagingDir())
	for _, e := range entries {
		marker := filepath.Join(x.stagingDir(), e.Name())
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
	tmp := filepath.Join(x.DataDir, "vzdump-tmp")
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
func (x *LocalExecutor) stagingArea(ctx context.Context, auth pve.Auth, pc config.PVE) (storage, dir string, err error) {
	var list []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Shared  int    `json:"shared"`
	}
	q := url.Values{"content": {"backup"}, "enabled": {"1"}}
	if err := x.PVE.Do(ctx, auth, "GET", "/nodes/"+pc.Node+"/storage", q, &list); err != nil {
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
		if err := x.PVE.Do(ctx, auth, "GET", "/storage/"+s.Storage, nil, &sc); err == nil && sc.Path != "" {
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
