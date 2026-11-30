// Package cleanup frees disk space on the Proxmox VE node Pylon runs on: old
// rotated logs, archived systemd journal files, old Proxmox task logs and old
// local vzdump backups. It never touches the S3 bucket.
//
// Every run can be a dry run (a preview of what would go), and only files that
// can't be in use are candidates: rotated or archived logs, never the live
// file a service writes to; backups through the Proxmox API, which skips
// protected backups and removes each archive's .log and .notes with it.
package cleanup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

// Paths are where the node keeps its logs. Tests and demo mode point them
// at a scratch directory.
type Paths struct {
	LogDir     string // rotated logs, e.g. /var/log
	JournalDir string // persistent systemd journal, e.g. /var/log/journal
	TaskDir    string // Proxmox task logs, e.g. /var/log/pve/tasks
}

func DefaultPaths() Paths {
	return Paths{LogDir: "/var/log", JournalDir: "/var/log/journal", TaskDir: "/var/log/pve/tasks"}
}

// Categories, in the order the UI shows them.
const (
	Logs    = "logs"
	Journal = "journal"
	Tasks   = "tasks"
	Backups = "backups"
)

var labels = map[string]string{
	Logs:    "Rotated log files",
	Journal: "Archived system journal",
	Tasks:   "Proxmox task logs",
	Backups: "Local vzdump backups",
}

// maxItems caps how many items a report lists per category; counts and
// sizes always cover everything.
const maxItems = 300

type Item struct {
	Path    string    `json:"path"` // file path, or the backup's volume id
	Storage string    `json:"storage,omitempty"`
	VMID    int       `json:"vmid,omitempty"`
	Size    int64     `json:"size"`
	Time    time.Time `json:"time"`
	Error   string    `json:"error,omitempty"`
}

type Category struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Enabled bool   `json:"enabled"`
	Rule    string `json:"rule"`
	// Found/Bytes: what matched the rule. Deleted/Freed: what was removed
	// (zero on a dry run). Failed: deletions that didn't work.
	Found   int    `json:"found"`
	Bytes   int64  `json:"bytes"`
	Deleted int    `json:"deleted"`
	Freed   int64  `json:"freed"`
	Failed  int    `json:"failed"`
	Items   []Item `json:"items"`
	More    int    `json:"more,omitempty"` // items matched but not listed
	Note    string `json:"note,omitempty"`
	Error   string `json:"error,omitempty"`
}

type Report struct {
	Time       time.Time  `json:"time"`
	DryRun     bool       `json:"dryRun"`
	Trigger    string     `json:"trigger"` // manual | schedule
	User       string     `json:"user,omitempty"`
	Node       string     `json:"node"`
	Duration   float64    `json:"durationSeconds"`
	Found      int        `json:"found"`
	Bytes      int64      `json:"bytes"`
	Deleted    int        `json:"deleted"`
	Freed      int64      `json:"freed"`
	Failed     int        `json:"failed"`
	Categories []Category `json:"categories"`
}

// Summary is a one-line description for the audit log.
func (r Report) Summary() string {
	if r.DryRun {
		return fmt.Sprintf("%d item(s), %s", r.Found, human(r.Bytes))
	}
	s := fmt.Sprintf("deleted %d item(s), freed %s", r.Deleted, human(r.Freed))
	if r.Failed > 0 {
		s += fmt.Sprintf(", %d failed", r.Failed)
	}
	return s
}

// Cleaner runs cleanups on this node. One runs at a time.
type Cleaner struct {
	Paths   Paths
	PVE     *pve.Client
	DataDir string // keeps the last real run in cleanup-state.json
	Node    func() string

	mu   sync.Mutex
	last *Report
}

var ErrBusy = errors.New("a cleanup is already running")

func (c *Cleaner) stateFile() string { return filepath.Join(c.DataDir, "cleanup-state.json") }

// Last returns the last cleanup that deleted things (not a preview), if any.
func (c *Cleaner) Last() *Report {
	if c.last != nil {
		r := *c.last
		return &r
	}
	b, err := os.ReadFile(c.stateFile())
	if err != nil {
		return nil
	}
	var r Report
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

// Validate checks a rule set before it's saved or run.
func Validate(cfg config.Cleanup) error {
	for _, r := range []struct {
		name string
		rule config.AgeRule
		min  int
	}{{"rotated logs", cfg.Logs, 1}, {"journal", cfg.Journal, 1}, {"task logs", cfg.Tasks, 7}} {
		if r.rule.Enabled && (r.rule.Days < r.min || r.rule.Days > 3650) {
			return fmt.Errorf("%s: days must be between %d and 3650", r.name, r.min)
		}
	}
	b := cfg.Backups
	if b.Enabled {
		if b.Days < 1 || b.Days > 3650 {
			return errors.New("local backups: days must be between 1 and 3650")
		}
		if b.KeepPerGuest < 1 || b.KeepPerGuest > 100 {
			return errors.New("local backups: keep at least 1 (and at most 100) backup per guest")
		}
	}
	return nil
}

// Run finds (and unless dryRun, deletes) what cfg's rules match. auth is used
// for the Proxmox API calls of the backups rule.
func (c *Cleaner) Run(ctx context.Context, cfg config.Cleanup, auth pve.Auth, dryRun bool, trigger, user string) (Report, error) {
	if err := Validate(cfg); err != nil {
		return Report{}, err
	}
	if !c.mu.TryLock() {
		return Report{}, ErrBusy
	}
	defer c.mu.Unlock()

	start := time.Now()
	rep := Report{Time: start.UTC(), DryRun: dryRun, Trigger: trigger, User: user, Node: c.Node()}
	add := func(cat Category) {
		cat.Label = labels[cat.ID]
		if len(cat.Items) > maxItems {
			cat.More = len(cat.Items) - maxItems
			cat.Items = cat.Items[:maxItems]
		}
		if cat.Items == nil {
			cat.Items = []Item{}
		}
		rep.Found += cat.Found
		rep.Bytes += cat.Bytes
		rep.Deleted += cat.Deleted
		rep.Freed += cat.Freed
		rep.Failed += cat.Failed
		rep.Categories = append(rep.Categories, cat)
	}

	add(c.files(Logs, cfg.Logs, start, dryRun, c.rotatedLogs))
	add(c.files(Journal, cfg.Journal, start, dryRun, c.archivedJournal))
	add(c.files(Tasks, cfg.Tasks, start, dryRun, c.taskLogs))
	add(c.backups(ctx, cfg.Backups, auth, start, dryRun))

	rep.Duration = time.Since(start).Seconds()
	if !dryRun {
		r := rep
		c.last = &r
		if c.DataDir != "" {
			if b, err := json.Marshal(rep); err == nil {
				tmp := c.stateFile() + ".tmp"
				if os.WriteFile(tmp, b, 0o600) == nil {
					_ = os.Rename(tmp, c.stateFile())
				}
			}
		}
	}
	return rep, nil
}

// ---- files ----

type finder func(cutoff time.Time) ([]Item, string, error)

// files runs one file-based rule: find candidates older than the rule's age,
// then delete them unless dryRun.
func (c *Cleaner) files(id string, rule config.AgeRule, now time.Time, dryRun bool, find finder) Category {
	cat := Category{ID: id, Enabled: rule.Enabled, Rule: fmt.Sprintf("older than %d days", rule.Days)}
	if !rule.Enabled {
		return cat
	}
	items, note, err := find(now.AddDate(0, 0, -rule.Days))
	cat.Note = note
	if err != nil {
		cat.Error = err.Error()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Time.Before(items[j].Time) }) // oldest first
	for i := range items {
		cat.Found++
		cat.Bytes += items[i].Size
		if dryRun {
			continue
		}
		if err := os.Remove(items[i].Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			items[i].Error = err.Error()
			cat.Failed++
			continue
		}
		cat.Deleted++
		cat.Freed += items[i].Size
	}
	cat.Items = items
	return cat
}

// rotatedName matches files that log rotation has finished with: numbered
// (syslog.1, syslog.2.gz), compressed, dated (pveproxy/access.log-20261101)
// or .old. A live log file never matches.
var rotatedName = regexp.MustCompile(`(\.[0-9]+(\.(gz|xz|bz2|zst))?|\.(gz|xz|bz2|zst)|\.old|-[0-9]{8}(\.(gz|xz|bz2|zst))?)$`)

func (c *Cleaner) rotatedLogs(cutoff time.Time) ([]Item, string, error) {
	root := c.Paths.LogDir
	if root == "" {
		return nil, "", nil
	}
	skip := map[string]bool{}
	for _, d := range []string{c.Paths.JournalDir, c.Paths.TaskDir} {
		if d != "" {
			skip[filepath.Clean(d)] = true
		}
	}
	var out []Item
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil // unreadable subfolder: skip it
		}
		if d.IsDir() {
			if skip[filepath.Clean(p)] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !rotatedName.MatchString(d.Name()) {
			return nil
		}
		if it, ok := oldFile(p, d, cutoff); ok {
			out = append(out, it)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, root + " doesn't exist on this node", nil
	}
	return out, "", err
}

// archivedJournal finds journal files journald has closed: their names have
// an @ (system@….journal, user-1000@….journal~). The active system.journal
// never does. Deleting them is what `journalctl --vacuum-time` does.
func (c *Cleaner) archivedJournal(cutoff time.Time) ([]Item, string, error) {
	root := c.Paths.JournalDir
	if root == "" {
		return nil, "", nil
	}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "This node keeps its journal in memory only (no " + root + "), so there's nothing to clean.", nil
	}
	if err != nil {
		return nil, "", err
	}
	var out []Item
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(root, dir.Name()))
		for _, f := range files {
			n := f.Name()
			if !f.Type().IsRegular() || !strings.Contains(n, "@") || !(strings.HasSuffix(n, ".journal") || strings.HasSuffix(n, ".journal~")) {
				continue
			}
			if it, ok := oldFile(filepath.Join(root, dir.Name(), n), f, cutoff); ok {
				out = append(out, it)
			}
		}
	}
	return out, "", nil
}

// taskLogs finds Proxmox task logs: /var/log/pve/tasks/<0-F>/UPID:…. The
// index and active files that list the tasks stay; Proxmox shows an old task
// whose log was removed with an empty log.
func (c *Cleaner) taskLogs(cutoff time.Time) ([]Item, string, error) {
	root := c.Paths.TaskDir
	if root == "" {
		return nil, "", nil
	}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, root + " doesn't exist on this node", nil
	}
	if err != nil {
		return nil, "", err
	}
	var out []Item
	for _, dir := range dirs {
		if !dir.IsDir() || len(dir.Name()) != 1 {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(root, dir.Name()))
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasPrefix(f.Name(), "UPID:") {
				continue
			}
			if it, ok := oldFile(filepath.Join(root, dir.Name(), f.Name()), f, cutoff); ok {
				out = append(out, it)
			}
		}
	}
	return out, "", nil
}

func oldFile(path string, d fs.DirEntry, cutoff time.Time) (Item, bool) {
	info, err := d.Info()
	if err != nil || !info.ModTime().Before(cutoff) {
		return Item{}, false
	}
	return Item{Path: path, Size: info.Size(), Time: info.ModTime().UTC()}, true
}

// ---- local backups ----

// stagedMarker is in the name of archives Pylon stages for a restore; those
// are Pylon's own temporary files and are cleaned up by the restore itself.
const stagedMarker = "-pylon-restore-"

type volume struct {
	Volid     string `json:"volid"`
	VMID      int    `json:"vmid"`
	Size      int64  `json:"size"`
	Ctime     int64  `json:"ctime"`
	Protected int    `json:"protected"`
	storage   string
}

func (c *Cleaner) backups(ctx context.Context, rule config.BackupCleanup, auth pve.Auth, now time.Time, dryRun bool) Category {
	cat := Category{ID: Backups, Enabled: rule.Enabled,
		Rule: fmt.Sprintf("older than %d days, keeping the newest %d of each guest on each storage", rule.Days, rule.KeepPerGuest)}
	if !rule.Enabled {
		return cat
	}
	if c.PVE == nil {
		cat.Error = "no Proxmox API client"
		return cat
	}
	node := c.Node()
	var storages []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
	}
	q := url.Values{"content": {"backup"}, "enabled": {"1"}}
	if err := c.PVE.Do(ctx, auth, "GET", "/nodes/"+node+"/storage", q, &storages); err != nil {
		cat.Error = "can't list storages: " + err.Error()
		return cat
	}
	cutoff := now.AddDate(0, 0, -rule.Days)
	var cands []volume
	var skipped []string
	protected := 0
	for _, st := range storages {
		if st.Type == "pbs" { // Proxmox Backup Server prunes with its own rules
			skipped = append(skipped, st.Storage)
			continue
		}
		var vols []volume
		path := "/nodes/" + node + "/storage/" + st.Storage + "/content"
		if err := c.PVE.Do(ctx, auth, "GET", path, url.Values{"content": {"backup"}}, &vols); err != nil {
			cat.Error = strings.TrimPrefix(cat.Error+"; ", "; ") + st.Storage + ": " + err.Error()
			continue
		}
		byGuest := map[int][]volume{}
		for _, v := range vols {
			v.storage = st.Storage
			byGuest[v.VMID] = append(byGuest[v.VMID], v)
		}
		for _, list := range byGuest {
			sort.Slice(list, func(i, j int) bool { return list[i].Ctime > list[j].Ctime }) // newest first
			kept := 0
			for _, v := range list {
				if strings.Contains(v.Volid, stagedMarker) {
					continue
				}
				if kept < rule.KeepPerGuest {
					kept++
					continue
				}
				if !time.Unix(v.Ctime, 0).Before(cutoff) {
					continue
				}
				if v.Protected == 1 {
					protected++
					continue
				}
				cands = append(cands, v)
			}
		}
	}
	var notes []string
	if protected > 0 {
		notes = append(notes, fmt.Sprintf("%d protected backup(s) skipped", protected))
	}
	if len(skipped) > 0 {
		notes = append(notes, "Proxmox Backup Server storage skipped ("+strings.Join(skipped, ", ")+"); it prunes with its own rules")
	}
	if len(storages) == 0 {
		notes = append(notes, "no storage on "+node+" holds backups")
	}
	cat.Note = strings.Join(notes, ". ")

	sort.Slice(cands, func(i, j int) bool { return cands[i].Ctime < cands[j].Ctime }) // oldest first
	for _, v := range cands {
		it := Item{Path: v.Volid, Storage: v.storage, VMID: v.VMID, Size: v.Size, Time: time.Unix(v.Ctime, 0).UTC()}
		cat.Found++
		cat.Bytes += v.Size
		if !dryRun {
			if err := c.deleteVolume(ctx, auth, node, v); err != nil {
				it.Error = err.Error()
				cat.Failed++
			} else {
				cat.Deleted++
				cat.Freed += v.Size
			}
		}
		cat.Items = append(cat.Items, it)
	}
	return cat
}

// deleteVolume removes a backup through Proxmox, which also removes its .log
// and .notes. Newer Proxmox versions answer with a task to wait for.
func (c *Cleaner) deleteVolume(ctx context.Context, auth pve.Auth, node string, v volume) error {
	var res json.RawMessage
	path := "/nodes/" + node + "/storage/" + v.storage + "/content/" + url.PathEscape(v.Volid)
	if err := c.PVE.Do(ctx, auth, "DELETE", path, nil, &res); err != nil {
		return err
	}
	var upid string
	if json.Unmarshal(res, &upid) == nil && strings.HasPrefix(upid, "UPID:") {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		return c.PVE.WaitTask(wctx, auth, node, upid)
	}
	return nil
}

func human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ---- daily automatic cleanup ----

// AutoAt is the local time of day the automatic cleanup runs: after the
// usual nightly backup window, before Pylon's own update check (05:15).
const autoHour, autoMinute = 4, 20

// NextAuto is when the automatic cleanup runs next after now.
func NextAuto(now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), autoHour, autoMinute, 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// Loop runs the cleanup once a day while cfg().Cleanup.Auto is on. Scheduled
// runs use the API token from Settings, like scheduled backups. done (may be
// nil) is told about each run, for the audit log.
func (c *Cleaner) Loop(ctx context.Context, cfg func() config.Config, done func(Report, error)) {
	next := NextAuto(time.Now())
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if now.Before(next) {
				continue
			}
			next = NextAuto(now)
			conf := cfg()
			if !conf.Cleanup.Auto {
				continue
			}
			rep, err := c.Run(ctx, conf.Cleanup, pve.Auth{APIToken: conf.PVE.APIToken}, false, "schedule", "")
			if done != nil {
				done(rep, err)
			}
		}
	}
}
