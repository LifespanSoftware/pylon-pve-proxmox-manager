package server

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/pylon-ve/pylon/internal/pve"
)

func TestHealth(t *testing.T) {
	e := newEnv(t)
	w := e.do("GET", "/health", "", nil) // no sign-in
	var out struct {
		Status  string            `json:"status"`
		Version string            `json:"version"`
		Checks  map[string]string `json:"checks"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.Status != "ok" || out.Version == "" || out.Checks["pve"] != "ok" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	// Proxmox down: 503, and which check failed.
	e.srv.PVE = pve.New("http://127.0.0.1:1", false)
	w = e.do("GET", "/health", "", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 503 || out.Status != "degraded" || out.Checks["pve"] != "unreachable" {
		t.Fatalf("pve down: %d %s", w.Code, w.Body)
	}

	// Data directory not writable.
	if os.Getuid() != 0 { // root can write anywhere
		e.srv.PVE = e.client
		_ = os.Chmod(e.dir, 0o500)
		defer os.Chmod(e.dir, 0o700)
		w = e.do("GET", "/health", "", nil)
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 503 || out.Checks["dataDir"] != "not writable" {
			t.Fatalf("read-only data dir: %d %s", w.Code, w.Body)
		}
	}
}
