package backup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

func stagingFor(t *testing.T, storages string, configs map[string]string) (string, string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api2/json/nodes/pve1/storage" && r.URL.Query().Get("content") == "backup":
			_, _ = w.Write([]byte(`{"data":` + storages + `}`))
		case strings.HasPrefix(r.URL.Path, "/api2/json/storage/"):
			c, ok := configs[strings.TrimPrefix(r.URL.Path, "/api2/json/storage/")]
			if !ok {
				w.WriteHeader(403)
				return
			}
			_, _ = w.Write([]byte(`{"data":` + c + `}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	x := &LocalExecutor{PVE: pve.New(srv.URL, false)}
	return x.stagingArea(context.Background(), pve.Auth{APIToken: "a!b=c"},
		config.PVE{Node: "pve1", DumpStorage: "local", DumpDir: "/var/lib/vz/dump"})
}

func TestStagingArea(t *testing.T) {
	// The reported setup: "local" doesn't allow backups, an NFS share does.
	st, dir, err := stagingFor(t, `[{"storage":"nas","type":"nfs","shared":1}]`, map[string]string{"nas": `{"path":"/mnt/pve/nas"}`})
	if err != nil || st != "nas" || dir != "/mnt/pve/nas/dump" {
		t.Fatalf("got %q %q %v", st, dir, err)
	}
	// Node-local directory storage is preferred over a shared one.
	st, _, _ = stagingFor(t, `[{"storage":"nas","type":"nfs","shared":1},{"storage":"backups","type":"dir","shared":0}]`,
		map[string]string{"nas": `{"path":"/mnt/pve/nas"}`, "backups": `{"path":"/srv/backups"}`})
	if st != "backups" {
		t.Fatalf("picked %q, want node-local storage", st)
	}
	// Nothing accepts backups: a clear message on how to fix it.
	_, _, err = stagingFor(t, `[]`, nil)
	if err == nil || !strings.Contains(err.Error(), "VZDump backup file") {
		t.Fatalf("want guidance, got %v", err)
	}
	// Only a PBS storage (no path): explain why it can't be used.
	_, _, err = stagingFor(t, `[{"storage":"pbs","type":"pbs","shared":1}]`, map[string]string{"pbs": `{}`})
	if err == nil || !strings.Contains(err.Error(), "pbs") {
		t.Fatalf("want PBS explanation, got %v", err)
	}
	// Token can't read storage config: trust the configured storage and dir.
	st, dir, err = stagingFor(t, `[{"storage":"local","type":"dir","shared":0}]`, nil)
	if err != nil || st != "local" || dir != "/var/lib/vz/dump" {
		t.Fatalf("fallback got %q %q %v", st, dir, err)
	}
}

func TestStagedName(t *testing.T) {
	cases := map[string]string{
		"vzdump-qemu-101-2026_11_27-02_30_00.vma.zst.age": "vzdump-qemu-101-2026_11_27-02_30_00-pylon-restore-r1.vma.zst",
		"vzdump-lxc-210-2026_11_27-21_58_59.tar.zst":      "vzdump-lxc-210-2026_11_27-21_58_59-pylon-restore-r1.tar.zst",
		"vzdump-qemu-5-2026_01_01-00_00_00.vma":           "vzdump-qemu-5-2026_01_01-00_00_00-pylon-restore-r1.vma",
	}
	for in, want := range cases {
		got := stagedName(in, "r1")
		if got != want {
			t.Errorf("stagedName(%q) = %q, want %q", in, got, want)
		}
		// Proxmox recognises a backup by the vzdump-<type>-<vmid>- prefix and
		// the format extension, both of which must survive.
		if !strings.HasPrefix(got, in[:strings.Index(in, "-2026")+1]) {
			t.Errorf("%q lost its vzdump prefix", got)
		}
	}
}

// Simulates Pylon dying mid-restore: next start removes the staged archive,
// but never a real backup, even if a record points at one.
func TestCleanupLeftovers(t *testing.T) {
	data, dump := t.TempDir(), t.TempDir()
	r := &LocalExecutor{DataDir: data}
	staged := filepath.Join(dump, stagedName("vzdump-qemu-101-2026_11_27-02_30_00.vma.zst", "crashed"))
	mine := filepath.Join(dump, "vzdump-qemu-101-2026_11_27-02_30_00.vma.zst") // a person's own backup
	for _, f := range []string{staged, mine} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.trackStaged("crashed", staged); err != nil {
		t.Fatal(err)
	}
	if err := r.trackStaged("tampered", mine); err != nil { // must never delete this one
		t.Fatal(err)
	}
	tmp := filepath.Join(data, "vzdump-tmp", "vzdump-lxc-100-x.tmp", "etc")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}

	r.CleanupLeftovers()

	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("staged archive from the interrupted restore is still there")
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("a normal vzdump backup was deleted: %v", err)
	}
	if left, _ := os.ReadDir(r.stagingDir()); len(left) != 0 {
		t.Errorf("restore records not cleared: %v", left)
	}
	if left, _ := os.ReadDir(filepath.Join(data, "vzdump-tmp")); len(left) != 0 {
		t.Errorf("vzdump-tmp not cleared: %v", left)
	}
}
