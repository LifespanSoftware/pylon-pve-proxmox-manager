package updates

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kept versions: pylon-update keeps the binary it replaces in versions/ in
// the data dir (the newest three), with the config layout it reads, so an
// admin can go back to one from the Updates page.

type Version struct {
	Version string    `json:"version"`
	Schema  int       `json:"schema"` // newest config layout it reads
	Kept    time.Time `json:"kept"`
	Size    int64     `json:"size"`
}

var versionFile = regexp.MustCompile(`^pylon-(v\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)$`)

// ListVersions returns the kept versions, newest first, without current.
func ListVersions(dataDir, current string) []Version {
	dir := filepath.Join(dataDir, "versions")
	entries, _ := os.ReadDir(dir)
	out := []Version{}
	for _, e := range entries {
		m := versionFile.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() || m[1] == current {
			continue
		}
		v := Version{Version: m[1], Schema: 1}
		if info, err := e.Info(); err == nil {
			v.Kept, v.Size = info.ModTime(), info.Size()
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name()+".schema")); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
				v.Schema = n
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kept.After(out[j].Kept) })
	return out
}

// Hold is the version gone back to while automatic updates are paused
// after going back, or "".
func Hold(dataDir string) string {
	b, _ := os.ReadFile(filepath.Join(dataDir, "update-hold"))
	return strings.TrimSpace(string(b))
}

// Resume turns automatic updates back on after going back.
func (s *Systemd) Resume(ctx context.Context, dataDir string) error {
	if err := s.SetTimer(ctx, true); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dataDir, "update-hold")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Rollback runs pylon-update --rollback version in its own unit.
func (s *Systemd) Rollback(ctx context.Context, version string) error {
	if !versionFile.MatchString("pylon-" + version) {
		return fmt.Errorf("%q isn't a version", version)
	}
	args := []string{"--unit=" + manualUnit, "--collect", "--no-block", "--description=Pylon going back to " + version, s.Updater, "--rollback", version}
	if out, err := s.Exec(ctx, "systemd-run", args...); err != nil {
		return fmt.Errorf("couldn't start pylon-update: %s", strings.TrimSpace(out+" "+err.Error()))
	}
	return nil
}

// Progress is what pylon-update writes while it installs or goes back.
type Progress struct {
	Action  string    `json:"action"` // update | rollback
	From    string    `json:"from"`
	To      string    `json:"to"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	Step    string    `json:"step"` // check | download | verify | backup | install | restart | health | finished | failed
	Percent int       `json:"percent"`
	Done    bool      `json:"done"`
	OK      bool      `json:"ok"`
	Message string    `json:"message,omitempty"`
	Log     []string  `json:"log,omitempty"`
}

// ReadProgress returns the latest install's progress and its log.
func ReadProgress(dataDir string) *Progress {
	b, err := os.ReadFile(filepath.Join(dataDir, "update-progress.json"))
	if err != nil {
		return nil
	}
	var p Progress
	if jsonUnmarshal(b, &p) != nil {
		return nil
	}
	if l, err := os.ReadFile(filepath.Join(dataDir, "update-progress.log")); err == nil {
		lines := strings.Split(strings.TrimRight(string(l), "\n"), "\n")
		if len(lines) > 200 {
			lines = lines[len(lines)-200:]
		}
		if len(lines) == 1 && lines[0] == "" {
			lines = nil
		}
		p.Log = lines
	}
	return &p
}
