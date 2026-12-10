// Package updates tells Pylon's UI about new releases and about what the
// node's updater (pylon-update, run daily by pylon-update.timer) last did,
// and lets an administrator start an update or turn the timer on and off.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Release is a published GitHub release.
type Release struct {
	Tag       string    `json:"tag"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Notes     string    `json:"notes"`
	Published time.Time `json:"published"`
}

// Checker asks GitHub for the latest stable release, at most every TTL.
type Checker struct {
	APIURL string // .../repos/<owner>/<repo>/releases/latest
	HTTP   *http.Client
	TTL    time.Duration

	mu      sync.Mutex
	latest  *Release
	err     error
	checked time.Time
}

const defaultRepo = "LifespanSoftware/pylon-pve-proxmox-manager"

// NewChecker uses PYLON_REPO (as pylon-update does) or Pylon's own repository.
func NewChecker() *Checker {
	repo := os.Getenv("PYLON_REPO")
	if repo == "" {
		repo = defaultRepo
	}
	api := os.Getenv("PYLON_RELEASES_API")
	if api == "" {
		api = "https://api.github.com/repos/" + repo + "/releases/latest"
	}
	return &Checker{APIURL: api, HTTP: &http.Client{Timeout: 15 * time.Second}, TTL: 6 * time.Hour}
}

// Latest returns the cached release, fetching it if it's older than TTL or force is set.
func (c *Checker) Latest(ctx context.Context, force bool) (*Release, time.Time, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fresh := time.Since(c.checked) < c.TTL
	if c.err != nil {
		fresh = time.Since(c.checked) < 15*time.Minute // retry failures sooner
	}
	if fresh && !force {
		return c.latest, c.checked, c.err
	}
	r, err := c.fetch(ctx)
	c.checked = time.Now()
	c.err = err
	if err == nil {
		c.latest = r
	}
	return c.latest, c.checked, c.err
}

func (c *Checker) fetch(ctx context.Context) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "pylon-update-check")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach GitHub to check for updates: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("no published release yet")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %s when checking for updates", resp.Status)
	}
	var gh struct {
		Tag       string    `json:"tag_name"`
		Name      string    `json:"name"`
		URL       string    `json:"html_url"`
		Body      string    `json:"body"`
		Published time.Time `json:"published_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&gh); err != nil {
		return nil, err
	}
	return &Release{Tag: gh.Tag, Name: gh.Name, URL: gh.URL, Notes: gh.Body, Published: gh.Published}, nil
}

// parse turns "v1.2.3" into numbers; ok is false for "dev" and other non-releases.
func parse(v string) (out [3]int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// IsRelease: v is a release version like v1.2.3 (not "dev" or a git describe).
func IsRelease(v string) bool {
	_, ok := parse(v)
	return ok && !strings.Contains(v, "-")
}

// Newer reports whether candidate is a newer release than current.
func Newer(current, candidate string) bool {
	a, ok1 := parse(current)
	b, ok2 := parse(candidate)
	if !ok1 || !ok2 {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return b[i] > a[i]
		}
	}
	return false
}

// State is what pylon-update wrote about its last run (update-state.json).
type State struct {
	Time    time.Time `json:"time"`
	Result  string    `json:"result"` // up-to-date | available | busy | skipped | updated | rolled-back | went-back | error
	Current string    `json:"current"`
	Latest  string    `json:"latest"`
	Message string    `json:"message"`
	Check   bool      `json:"check"`
}

func ReadState(dataDir string) *State {
	b, err := os.ReadFile(filepath.Join(dataDir, "update-state.json"))
	if err != nil {
		return nil
	}
	var s State
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

// Failed is the release that failed to start here and is being skipped.
func Failed(dataDir string) string {
	b, _ := os.ReadFile(filepath.Join(dataDir, "update-failed"))
	return strings.TrimSpace(string(b))
}

// Systemd runs systemctl and systemd-run. Exec is swapped in tests.
type Systemd struct {
	Exec func(ctx context.Context, name string, args ...string) (string, error)
	// Updater is the pylon-update script.
	Updater string
	// UnitDir is where systemd units live (/etc/systemd/system); tests swap it.
	UnitDir string
}

func NewSystemd() *Systemd {
	return &Systemd{Updater: "/usr/local/sbin/pylon-update", Exec: func(ctx context.Context, name string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}}
}

const (
	timerUnit  = "pylon-update.timer"
	manualUnit = "pylon-update-now"
)

// Managed: the updater's timer is installed (Pylon was set up by install.sh).
func (s *Systemd) Managed(ctx context.Context) bool {
	out, err := s.Exec(ctx, "systemctl", "show", timerUnit, "--property=LoadState", "--value")
	return err == nil && out == "loaded"
}

func (s *Systemd) TimerEnabled(ctx context.Context) bool {
	out, _ := s.Exec(ctx, "systemctl", "is-enabled", timerUnit)
	return out == "enabled"
}

// NextRun is when the timer fires next, if known.
func (s *Systemd) NextRun(ctx context.Context) *time.Time {
	out, err := s.Exec(ctx, "systemctl", "show", timerUnit, "--property=NextElapseUSecRealtime", "--value")
	if err != nil || out == "" || out == "n/a" {
		return nil
	}
	for _, layout := range []string{"Mon 2006-01-02 15:04:05 MST", "Mon 2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, out); err == nil {
			return &t
		}
	}
	return nil
}

// Running: an update (scheduled or started from Pylon) is in progress.
func (s *Systemd) Running(ctx context.Context) bool {
	for _, u := range []string{"pylon-update.service", manualUnit + ".service"} {
		out, _ := s.Exec(ctx, "systemctl", "is-active", u)
		if out == "active" || out == "activating" {
			return true
		}
	}
	return false
}

// Start runs pylon-update now, in its own unit so it survives Pylon's restart.
func (s *Systemd) Start(ctx context.Context, force bool) error {
	args := []string{"--unit=" + manualUnit, "--collect", "--no-block", "--description=Pylon update started from Pylon", s.Updater}
	if force {
		args = append(args, "--force")
	}
	if out, err := s.Exec(ctx, "systemd-run", args...); err != nil {
		return fmt.Errorf("couldn't start pylon-update: %s", strings.TrimSpace(out+" "+err.Error()))
	}
	return nil
}

// SetTimer turns automatic updates on or off.
func (s *Systemd) SetTimer(ctx context.Context, on bool) error {
	verb := "disable"
	if on {
		verb = "enable"
	}
	if out, err := s.Exec(ctx, "systemctl", verb, "--now", timerUnit); err != nil {
		return fmt.Errorf("systemctl %s %s: %s", verb, timerUnit, strings.TrimSpace(out+" "+err.Error()))
	}
	return nil
}

// DataBackup is a copy of Pylon's data that pylon-update took before an
// update (update-backups/ in the data dir).
type DataBackup struct {
	Name string    `json:"name"`
	Time time.Time `json:"time"`
	From string    `json:"from"`
	To   string    `json:"to"`
	Size int64     `json:"size"`
}

var backupRE = regexp.MustCompile(`^pylon-data-(\d{8}-\d{6})-(.+)-to-(.+)\.tar\.gz$`)

// BackupDir is where pylon-update keeps them.
func BackupDir(dataDir string) string { return filepath.Join(dataDir, "update-backups") }

// ListBackups returns the backups taken before updates, newest first.
func ListBackups(dataDir string) []DataBackup {
	entries, _ := os.ReadDir(BackupDir(dataDir))
	out := []DataBackup{}
	for _, e := range entries {
		m := backupRE.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		t, err := time.ParseInLocation("20060102-150405", m[1], time.UTC)
		if err != nil {
			continue
		}
		b := DataBackup{Name: e.Name(), Time: t, From: m[2], To: m[3]}
		if info, err := e.Info(); err == nil {
			b.Size = info.Size()
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// BackupPath is the file for name, or "" if name isn't one of them.
func BackupPath(dataDir, name string) string {
	if !backupRE.MatchString(name) || strings.ContainsAny(name, `/\`) {
		return ""
	}
	return filepath.Join(BackupDir(dataDir), name)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
