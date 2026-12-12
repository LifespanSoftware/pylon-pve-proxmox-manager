package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

func TestValidateOptions(t *testing.T) {
	ok := []config.VzdumpOption{
		{Key: "ionice", Value: "7"},
		{Key: "--exclude-path", Value: "/var/cache/**"}, // leading -- is accepted
		{Key: "exclude-path", Value: "/tmp/*"},          // repeatable
		{Key: "", Value: ""},                            // empty row dropped
		{Key: "notes-template", Value: " {{guestname}} on {{node}} "},
	}
	got, err := ValidateOptions(ok)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[1].Key != "exclude-path" || got[3].Value != "{{guestname}} on {{node}}" {
		t.Fatalf("cleaned options wrong: %+v", got)
	}
	if a := strings.Join(optionArgs(got), " "); a != "--ionice 7 --exclude-path /var/cache/** --exclude-path /tmp/* --notes-template {{guestname}} on {{node}}" {
		t.Fatalf("args: %s", a)
	}

	bad := map[string][]config.VzdumpOption{
		"not allowlisted":    {{Key: "storage", Value: "local"}},
		"breaks streaming":   {{Key: "dumpdir", Value: "/tmp"}},
		"runs a hook script": {{Key: "script", Value: "/root/x.sh"}},
		"out of range":       {{Key: "ionice", Value: "9"}},
		"not a number":       {{Key: "lockwait", Value: "soon"}},
		"duplicate":          {{Key: "ionice", Value: "7"}, {Key: "ionice", Value: "5"}},
		"looks like a flag":  {{Key: "notes-template", Value: "--stdout"}},
		"control characters": {{Key: "notes-template", Value: "a\nb"}},
		"empty value":        {{Key: "ionice", Value: " "}},
		"relative tmpdir":    {{Key: "tmpdir", Value: "tmp"}},
	}
	for name, opts := range bad {
		if _, err := ValidateOptions(opts); err == nil {
			t.Errorf("%s: expected an error for %+v", name, opts)
		}
	}
}

// Unprivileged container backups run tar as a mapped uid that must be able
// to pass through the data dir to reach vzdump's temp dir (regression test:
// v0.1.1 made both 0700 and tar failed with exit code 2).
func TestVzdumpTmpIsReachableByMappedUID(t *testing.T) {
	data := filepath.Join(t.TempDir(), "pylon")
	if err := os.MkdirAll(filepath.Join(data, "vzdump-tmp"), 0o700); err != nil { // as v0.1.1 left it
		t.Fatal(err)
	}
	_ = os.Chmod(data, 0o700)
	r := &LocalExecutor{DataDir: data}
	dir, err := r.vzdumpTmp()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{data: 0o711, dir: 0o755} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
}

func TestShortenVzdumpError(t *testing.T) {
	in := `Backup of VM 100 failed - command 'set -o pipefail && lxc-usernsexec -m u:0:100000:65536 -m g:0:100000:65536 -- tar cpf - --totals --one-file-system -p --sparse '--xattrs-include=user.*' '--directory=/var/lib/pylon/vzdump-tmp/vzdump-lxc-100-2026_11_27-22_14_32.tmp' ./etc/vzdump/pct.conf --anchored '--exclude=./tmp/?*' -- . | zstd '--threads=8'' failed: exit code 2`
	want := "Backup of VM 100 failed - tar command failed: exit code 2"
	if got := shortenVzdumpError(in); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := shortenVzdumpError("disk is locked"); got != "disk is locked" {
		t.Fatalf("plain message changed: %q", got)
	}
}

func TestDeleteRuns(t *testing.T) {
	r := &Runner{DataDir: t.TempDir()}
	now := time.Now()
	for _, x := range []struct{ id, status string }{{"a", "error"}, {"b", "ok"}, {"c", "error"}, {"d", "running"}, {"e", "warning"}} {
		r.runs = append(r.runs, &Run{ID: x.id, Status: x.status, Started: now})
	}
	if n := r.Delete(func(x *Run) bool { return x.Status == "error" }); n != 2 {
		t.Fatalf("deleted %d failed runs, want 2", n)
	}
	if n := r.Delete(func(*Run) bool { return true }); n != 2 { // b and e; d is running
		t.Fatalf("deleted %d, want 2 (running run must be kept)", n)
	}
	if len(r.runs) != 1 || r.runs[0].ID != "d" {
		t.Fatalf("left %v", r.runs)
	}
	// History file reflects the deletion.
	b, err := os.ReadFile(filepath.Join(r.DataDir, "runs.json"))
	if err != nil || strings.Contains(string(b), `"id":"a"`) || !strings.Contains(string(b), `"id":"d"`) {
		t.Fatalf("runs.json not updated: %s %v", b, err)
	}
}

func TestMailArgs(t *testing.T) {
	if a := mailArgs(config.Job{}); a != nil {
		t.Fatalf("default should leave Proxmox's mail alone, got %v", a)
	}
	if a := strings.Join(mailArgs(config.Job{NoSuccessEmail: true}), " "); a != "--notification-mode legacy-sendmail --mailnotification failure" {
		t.Fatalf("got %q", a)
	}
	// It must survive the trip to an agent.
	if !(BackupSpec{NoSuccessEmail: true}).job().NoSuccessEmail {
		t.Fatal("BackupSpec.job dropped NoSuccessEmail")
	}
}
