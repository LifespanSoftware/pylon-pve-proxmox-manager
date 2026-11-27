package backup

import (
	"context"
	"net/http"
	"net/http/httptest"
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
	r := &Runner{PVE: pve.New(srv.URL, false)}
	return r.stagingArea(context.Background(), pve.Auth{APIToken: "a!b=c"},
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
