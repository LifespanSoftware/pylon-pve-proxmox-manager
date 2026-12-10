package updates

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func healthyEnv(t *testing.T) *scriptEnv {
	t.Helper()
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(health.Close)
	return newScriptEnv(t, "none", health.URL+"/")
}

func (e *scriptEnv) progress() map[string]any {
	var m map[string]any
	b, err := os.ReadFile(filepath.Join(e.data, "update-progress.json"))
	if err != nil || json.Unmarshal(b, &m) != nil {
		e.t.Fatalf("update-progress.json: %s %v", b, err)
	}
	return m
}

func TestUpdaterKeepsVersionsAndGoesBack(t *testing.T) {
	e := healthyEnv(t)
	if out, err := e.run(); err != nil || e.version() != "pylon "+newVer {
		t.Fatalf("update: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(e.data, "versions", "pylon-v1.0.0")); err != nil {
		t.Fatalf("v1.0.0 not kept: %v", err)
	}
	p := e.progress()
	if p["done"] != true || p["ok"] != true || p["step"] != "finished" || p["action"] != "update" || p["to"] != newVer {
		t.Errorf("progress after update: %v", p)
	}
	if b, _ := os.ReadFile(filepath.Join(e.data, "update-progress.log")); !strings.Contains(string(b), "downloading") {
		t.Errorf("progress log: %s", b)
	}
	if list := ListVersions(e.data, newVer); len(list) != 1 || list[0].Version != "v1.0.0" || list[0].Schema != 1 {
		t.Errorf("ListVersions: %+v", list)
	}

	out, err := e.run("--rollback", "v1.0.0")
	if err != nil || e.version() != "pylon v1.0.0" {
		t.Fatalf("going back: %v %s\n%s", err, e.version(), out)
	}
	if s := e.state(); s["result"] != "went-back" {
		t.Errorf("state: %v", s)
	}
	if p := e.progress(); p["action"] != "rollback" || p["ok"] != true || p["from"] != newVer {
		t.Errorf("progress after going back: %v", p)
	}
	if Hold(e.data) != "v1.0.0" {
		t.Errorf("hold: %q", Hold(e.data))
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "systemctl.log")); !strings.Contains(string(b), "disable --now pylon-update.timer") {
		t.Errorf("timer not paused:\n%s", b)
	}
	// The version left is kept too, so it can go forward again.
	if _, err := os.Stat(filepath.Join(e.data, "versions", "pylon-"+newVer)); err != nil {
		t.Errorf("%s not kept: %v", newVer, err)
	}
	// A data backup was taken before going back.
	if list, _ := filepath.Glob(filepath.Join(e.data, "update-backups", "pylon-data-*-"+newVer+"-to-v1.0.0.tar.gz")); len(list) != 1 {
		t.Errorf("no backup before going back: %v", list)
	}
}

func TestUpdaterKeepsThreeVersions(t *testing.T) {
	e := healthyEnv(t)
	dir := filepath.Join(e.data, "versions")
	_ = os.MkdirAll(dir, 0o700)
	for i := 1; i <= 4; i++ {
		f := filepath.Join(dir, fmt.Sprintf("pylon-v0.%d.0", i))
		_ = os.WriteFile(f, fakeBinary(fmt.Sprintf("v0.%d.0", i)), 0o755)
		_ = os.WriteFile(f+".schema", []byte("1\n"), 0o600)
		ts := time.Now().Add(-time.Duration(10-i) * time.Hour)
		_ = os.Chtimes(f, ts, ts)
	}
	if out, err := e.run(); err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	var names []string
	for _, v := range ListVersions(e.data, "") {
		names = append(names, v.Version)
	}
	if strings.Join(names, " ") != "v1.0.0 v0.4.0 v0.3.0" {
		t.Errorf("kept %v", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "pylon-v0.1.0.schema")); err == nil {
		t.Error("old .schema left behind")
	}
}

func TestUpdaterRefusesVersionThatCantReadConfig(t *testing.T) {
	e := healthyEnv(t)
	// The running Pylon knows its layout and says the data needs layout 2.
	_ = os.WriteFile(e.bin, []byte("#!/bin/sh\ncase \"$1 $2\" in\n'version --schema') echo 2 ;;\n'version '*) echo 'pylon v1.0.0' ;;\n'config-needs '*) echo '2 the smb target \"NAS\" needs Pylon 0.8.0 or later' ;;\nesac\n"), 0o755)
	dir := filepath.Join(e.data, "versions")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.7.0"), fakeBinary("v0.7.0"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.7.0.schema"), []byte("1\n"), 0o600)
	out, err := e.run("--rollback", "v0.7.0")
	if err == nil || e.version() != "pylon v1.0.0" {
		t.Fatalf("should refuse: %v %s\n%s", err, e.version(), out)
	}
	if s := e.state(); s["result"] != "error" || !strings.Contains(s["message"].(string), `can't read this Pylon's settings: the smb target "NAS"`) {
		t.Errorf("state: %v", s)
	}
	if p := e.progress(); p["done"] != true || p["ok"] != false {
		t.Errorf("progress: %v", p)
	}
	// Not kept at all.
	if out, err := e.run("--rollback", "v0.1.0"); err == nil || !strings.Contains(out, "isn't kept") || !strings.Contains(out, "v0.7.0") {
		t.Errorf("unknown version: %v\n%s", err, out)
	}
}
