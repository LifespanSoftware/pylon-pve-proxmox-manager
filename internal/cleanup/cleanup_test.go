package cleanup_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

func write(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("log line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-age)
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestFileRules(t *testing.T) {
	dir := t.TempDir()
	p := cleanup.Paths{LogDir: dir, JournalDir: filepath.Join(dir, "journal"), TaskDir: filepath.Join(dir, "pve/tasks")}
	old, recent := 90*24*time.Hour, 2*24*time.Hour
	gone := []string{
		"syslog.1", "syslog.2.gz", "pveproxy/access.log-20260101", "apt/term.log.3.xz", "dpkg.log.old",
		"journal/abc/system@0001-0002.journal", "journal/abc/user-1000@0003.journal~",
		"pve/tasks/A/UPID:pve1:0001:0002:0003:vzdump:101:root@pam:",
	}
	kept := []string{
		"syslog", "daemon.log", "pveproxy/access.log", // live logs, however old
		"syslog.4.gz",                         // rotated but recent
		"journal/abc/system.journal",          // active journal
		"pve/tasks/index", "pve/tasks/active", // Proxmox's task lists
		"pve/tasks/B/UPID:pve1:recent:", // recent task log
	}
	for _, f := range gone {
		write(t, filepath.Join(dir, f), old)
	}
	for _, f := range kept {
		age := old
		if f == "syslog.4.gz" || f == "pve/tasks/B/UPID:pve1:recent:" {
			age = recent
		}
		write(t, filepath.Join(dir, f), age)
	}
	c := &cleanup.Cleaner{Paths: p, Node: func() string { return "pve1" }, DataDir: t.TempDir()}
	rules := config.Cleanup{
		Logs:    config.AgeRule{Enabled: true, Days: 30},
		Journal: config.AgeRule{Enabled: true, Days: 30},
		Tasks:   config.AgeRule{Enabled: true, Days: 30},
	}

	prev, err := c.Run(context.Background(), rules, pve.Auth{}, true, "manual", "root@pam")
	if err != nil {
		t.Fatal(err)
	}
	if prev.Found != len(gone) || prev.Deleted != 0 {
		t.Fatalf("preview found %d (deleted %d), want %d (0): %+v", prev.Found, prev.Deleted, len(gone), prev.Categories)
	}
	for _, f := range gone {
		if !exists(filepath.Join(dir, f)) {
			t.Fatalf("preview deleted %s", f)
		}
	}
	if c.Last() != nil {
		t.Fatal("a preview was recorded as the last run")
	}

	rep, err := c.Run(context.Background(), rules, pve.Auth{}, false, "manual", "root@pam")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != len(gone) || rep.Failed != 0 {
		t.Fatalf("deleted %d (failed %d), want %d", rep.Deleted, rep.Failed, len(gone))
	}
	for _, f := range gone {
		if exists(filepath.Join(dir, f)) {
			t.Errorf("%s should have been deleted", f)
		}
	}
	for _, f := range kept {
		if !exists(filepath.Join(dir, f)) {
			t.Errorf("%s should have been kept", f)
		}
	}
	if last := c.Last(); last == nil || last.Deleted != len(gone) {
		t.Fatalf("last run not recorded: %+v", last)
	}
}

func TestDisabledRulesTouchNothing(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "syslog.9.gz"), 400*24*time.Hour)
	c := &cleanup.Cleaner{Paths: cleanup.Paths{LogDir: dir}, Node: func() string { return "pve1" }}
	rep, err := c.Run(context.Background(), config.Cleanup{}, pve.Auth{}, false, "manual", "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Found != 0 || !exists(filepath.Join(dir, "syslog.9.gz")) {
		t.Fatalf("disabled rules deleted something: %+v", rep)
	}
}

func TestValidate(t *testing.T) {
	bad := []config.Cleanup{
		{Logs: config.AgeRule{Enabled: true, Days: 0}},
		{Tasks: config.AgeRule{Enabled: true, Days: 3}},
		{Backups: config.BackupCleanup{Enabled: true, Days: 30, KeepPerGuest: 0}},
	}
	for _, b := range bad {
		if cleanup.Validate(b) == nil {
			t.Errorf("accepted %+v", b)
		}
	}
	if err := cleanup.Validate(config.DefaultCleanup()); err != nil {
		t.Errorf("defaults rejected: %v", err)
	}
}

func TestLocalBackups(t *testing.T) {
	client := pve.New(demo.NewPVE().Start(), false)
	auth := pve.Auth{APIToken: "root@pam!pylon=demo-token"}
	c := &cleanup.Cleaner{PVE: client, Node: func() string { return "pve1" }}
	rules := config.Cleanup{Backups: config.BackupCleanup{Enabled: true, Days: 30, KeepPerGuest: 2}}

	// The demo's pve1 has weekly backups of 101 and 103 on local (newest 3 h
	// old) and every 9 days of 102 on nas-nfs, one of them protected.
	rep, err := c.Run(context.Background(), rules, auth, false, "manual", "")
	if err != nil {
		t.Fatal(err)
	}
	cat := rep.Categories[3]
	if cat.ID != cleanup.Backups || cat.Error != "" {
		t.Fatalf("backups category: %+v", cat)
	}
	if cat.Deleted != 9 || cat.Failed != 0 {
		t.Fatalf("deleted %d (failed %d), want 9: %+v", cat.Deleted, cat.Failed, cat.Items)
	}
	if !strings.Contains(cat.Note, "1 protected") {
		t.Errorf("note should mention the protected backup: %q", cat.Note)
	}
	for _, it := range cat.Items {
		if time.Since(it.Time) < 30*24*time.Hour {
			t.Errorf("deleted a recent backup %s", it.Path)
		}
	}

	// Running again finds nothing: what's left is recent, kept or protected.
	again, err := c.Run(context.Background(), rules, auth, true, "manual", "")
	if err != nil {
		t.Fatal(err)
	}
	if again.Found != 0 {
		t.Fatalf("second run found %d: %+v", again.Found, again.Categories[3].Items)
	}

	// Keeping the newest per guest wins over age.
	keepAll := config.Cleanup{Backups: config.BackupCleanup{Enabled: true, Days: 1, KeepPerGuest: 100}}
	if r, _ := c.Run(context.Background(), keepAll, auth, true, "manual", ""); r.Found != 0 {
		t.Fatalf("keep 100 still found %d", r.Found)
	}
}

func TestNextAuto(t *testing.T) {
	loc := time.FixedZone("x", 3600)
	before := time.Date(2026, 11, 30, 3, 0, 0, 0, loc)
	if n := cleanup.NextAuto(before); n.Day() != 30 || n.Hour() != 4 || n.Minute() != 20 {
		t.Errorf("before 04:20: %v", n)
	}
	after := time.Date(2026, 11, 30, 4, 20, 0, 0, loc)
	if n := cleanup.NextAuto(after); n.Day() != 1 || n.Month() != 12 {
		t.Errorf("at 04:20: %v", n)
	}
}
