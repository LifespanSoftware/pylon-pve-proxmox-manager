package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

type testEnv struct {
	t       *testing.T
	dir     string
	cfg     *config.Store
	client  *pve.Client
	srv     *Server
	handler http.Handler
	host    string            // Host header for requests; an IP unless a test changes it
	headers map[string]string // extra request headers
	remote  string            // RemoteAddr, if not httptest's default
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	client := pve.New(demo.NewPVE().Start(), false)
	e := &testEnv{t: t, dir: dir, cfg: cfg, client: client, host: "10.0.0.11:8443"}
	e.restart()
	return e
}

// restart builds a fresh Server on the same data directory, like a Pylon
// update or reboot.
func (e *testEnv) restart() {
	run := backup.NewRunner(e.cfg, e.client, e.dir)
	e.srv = New(e.cfg, e.client, run, backup.NewScheduler(run))
	e.srv.HostsFile = filepath.Join(e.dir, "hosts")
	e.handler = e.srv.Handler()
}

func (e *testEnv) do(method, path, cookie string, body any) *httptest.ResponseRecorder {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Header.Set("X-Pylon", "1")
	r.Header.Set("Content-Type", "application/json")
	r.Host = e.host
	if e.remote != "" {
		r.RemoteAddr = e.remote
	}
	for k, v := range e.headers {
		r.Header.Set(k, v)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func (e *testEnv) login(user string) string {
	e.t.Helper()
	w := e.do("POST", "/api/login", "", map[string]string{"username": user, "password": "demo"})
	if w.Code != 200 {
		e.t.Fatalf("login %s: %d %s", user, w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie")
	return ""
}

func TestSessionsSurviveRestart(t *testing.T) {
	e := newEnv(t)
	c := e.login("root@pam")
	if w := e.do("GET", "/api/me", c, nil); w.Code != 200 {
		t.Fatalf("me: %d", w.Code)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(c)) {
		t.Fatal("sessions.json must not contain the cookie value")
	}
	if fi, _ := os.Stat(filepath.Join(e.dir, "sessions.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("sessions.json mode %v, want 0600", fi.Mode().Perm())
	}

	e.restart()
	if w := e.do("GET", "/api/me", c, nil); w.Code != 200 {
		t.Fatalf("after restart: %d %s", w.Code, w.Body)
	}

	// Logging out removes it from disk too.
	e.do("POST", "/api/logout", c, nil)
	e.restart()
	if w := e.do("GET", "/api/me", c, nil); w.Code != 401 {
		t.Fatalf("after logout and restart: %d", w.Code)
	}
}

func TestExpiredSessionsAreDropped(t *testing.T) {
	now := time.Now()
	cases := map[string]session{
		"idle":        {Created: now, TicketAt: now, LastSeen: now.Add(-idleLimit - time.Minute)},
		"too old":     {Created: now.Add(-maxAge - time.Minute), TicketAt: now, LastSeen: now},
		"dead ticket": {Created: now, TicketAt: now.Add(-ticketLife - time.Minute), LastSeen: now},
	}
	for name, ss := range cases {
		if !ss.expired(now) {
			t.Errorf("%s: should be expired", name)
		}
	}
	live := session{Created: now.Add(-time.Hour), TicketAt: now.Add(-90 * time.Minute), LastSeen: now}
	if live.expired(now) {
		t.Error("live session reported expired")
	}
	tok := session{Auth: pve.Auth{APIToken: "x"}, Created: now, TicketAt: now.Add(-5 * time.Hour), LastSeen: now}
	if tok.expired(now) {
		t.Error("token sessions don't have a ticket to expire")
	}
}

func TestRights(t *testing.T) {
	e := newEnv(t)
	root, op, viewer := e.login("root@pam"), e.login("operator@pve"), e.login("viewer@pve")

	var me struct {
		Admin  bool   `json:"admin"`
		Role   string `json:"role"`
		Rights Rights `json:"rights"`
	}
	_ = json.Unmarshal(e.do("GET", "/api/me", op, nil).Body.Bytes(), &me)
	if me.Admin || me.Role != "Operator" || !me.Rights.Backup || !me.Rights.Restore || me.Rights.Configure || !me.Rights.Audit || me.Rights.Users {
		t.Fatalf("operator rights: %+v", me)
	}

	target := map[string]any{"name": "t", "endpoint": "s3.example.com", "bucket": "b", "accessKey": "a", "secretKey": "s"}
	if w := e.do("POST", "/api/targets", op, target); w.Code != 403 || !strings.Contains(w.Body.String(), "Sys.Modify") {
		t.Fatalf("operator creating a target: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/targets", root, target); w.Code != 200 {
		t.Fatalf("root creating a target: %d %s", w.Code, w.Body)
	}
	// Operators pass Pylon's check for backups (Proxmox then checks the guest itself).
	if w := e.do("POST", "/api/backup-now", op, map[string]any{"targetId": "nope", "vmid": 100}); w.Code == 403 {
		t.Fatalf("operator backup-now refused by Pylon: %s", w.Body)
	}
	if w := e.do("POST", "/api/backup-now", viewer, map[string]any{"targetId": "nope", "vmid": 100}); w.Code != 403 {
		t.Fatalf("viewer backup-now: %d", w.Code)
	}
	if w := e.do("POST", "/api/restore", viewer, map[string]any{"targetId": "nope", "key": "k"}); w.Code != 403 {
		t.Fatalf("viewer restore: %d", w.Code)
	}
	if w := e.do("GET", "/api/users", op, nil); w.Code != 403 {
		t.Fatalf("operator users: %d", w.Code)
	}
	if w := e.do("GET", "/api/audit", viewer, nil); w.Code != 200 {
		t.Fatalf("viewer audit: %d", w.Code)
	}
}

func TestAuditLog(t *testing.T) {
	e := newEnv(t)
	e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "nope"})
	root := e.login("root@pam")
	w := e.do("POST", "/api/targets", root, map[string]any{"name": "R2", "endpoint": "r2.example.com", "bucket": "b",
		"accessKey": "AK", "secretKey": "SUPERSECRET"})
	var tgt struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &tgt)
	e.do("PUT", "/api/targets/"+tgt.ID, root, map[string]any{"name": "R2", "endpoint": "r2.example.com", "bucket": "b2",
		"accessKey": "AK", "secretKey": "OTHERSECRET"})
	e.do("POST", "/api/jobs", root, map[string]any{"name": "Nightly", "targetId": tgt.ID, "all": true, "schedule": "30 2 * * *",
		"encryptPassphrase": "PASSPHRASE"})
	e.do("DELETE", "/api/targets/"+tgt.ID, root, nil) // refused: the job uses it

	e.restart() // the log is read back from disk
	var list []AuditEntry
	_ = json.Unmarshal(e.do("GET", "/api/audit", root, nil).Body.Bytes(), &list)
	var got []string
	for i := len(list) - 1; i >= 0; i-- {
		x := list[i]
		res := "ok"
		if !x.OK {
			res = "failed"
		}
		got = append(got, x.User+" "+x.Action+" "+res)
	}
	want := []string{"root@pam login failed", "root@pam login ok", "root@pam target.create ok", "root@pam target.update ok",
		"root@pam job.create ok", "root@pam target.delete failed"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if list[2].Detail != "bucket b → b2; secret key changed" {
		t.Errorf("target update detail: %q", list[2].Detail)
	}
	if !strings.Contains(list[0].Error, `job "Nightly"`) {
		t.Errorf("delete error: %q", list[0].Error)
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "audit.jsonl"))
	for _, secret := range []string{"SUPERSECRET", "OTHERSECRET", "PASSPHRASE", "nope"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("audit.jsonl contains %q", secret)
		}
	}

	// Filters and CSV.
	_ = json.Unmarshal(e.do("GET", "/api/audit?action=target", root, nil).Body.Bytes(), &list)
	if len(list) != 3 {
		t.Errorf("action=target: %d entries", len(list))
	}
	_ = json.Unmarshal(e.do("GET", "/api/audit?failed=1", root, nil).Body.Bytes(), &list)
	if len(list) != 2 {
		t.Errorf("failed=1: %d entries", len(list))
	}
	csv := e.do("GET", "/api/audit?format=csv", root, nil)
	if !strings.HasPrefix(csv.Body.String(), "time,user,action") || !strings.Contains(csv.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("csv: %q", csv.Body.String()[:40])
	}
}

func TestAuditTrim(t *testing.T) {
	dir := t.TempDir()
	a := openAudit(dir)
	for i := 0; i < 2*auditKeep+10; i++ {
		a.add(AuditEntry{Action: "x", OK: true})
	}
	if len(a.entries) != auditKeep {
		t.Fatalf("kept %d", len(a.entries))
	}
	b := openAudit(dir)
	if len(b.entries) != auditKeep || b.lines > 2*auditKeep {
		t.Fatalf("reloaded %d entries, %d lines", len(b.entries), b.lines)
	}
}

func TestUpdatesEndpoints(t *testing.T) {
	e := newEnv(t)
	root, viewer := e.login("root@pam"), e.login("viewer@pve")
	_ = os.WriteFile(filepath.Join(e.dir, "update-state.json"), []byte(`{"time":"2026-11-30T05:31:00Z","result":"busy","current":"v0.3.0","latest":"v0.4.0","message":"a backup was running","check":false}`), 0o644)
	var st map[string]any
	_ = json.Unmarshal(e.do("GET", "/api/updates", viewer, nil).Body.Bytes(), &st)
	if lr, _ := st["lastRun"].(map[string]any); lr["result"] != "busy" || st["managed"] != false {
		t.Fatalf("status: %v", st)
	}
	// No updater on this machine: refused, and audited.
	if w := e.do("POST", "/api/updates/run", root, nil); w.Code != 409 || !strings.Contains(w.Body.String(), "install.sh") {
		t.Errorf("run unmanaged: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/updates/run", viewer, nil); w.Code != 403 {
		t.Errorf("viewer run: %d", w.Code)
	}
	if w := e.do("PUT", "/api/updates/auto", viewer, map[string]bool{"enabled": false}); w.Code != 403 {
		t.Errorf("viewer auto: %d", w.Code)
	}
	var list []AuditEntry
	_ = json.Unmarshal(e.do("GET", "/api/audit?action=update", root, nil).Body.Bytes(), &list)
	if len(list) != 1 || list[0].OK {
		t.Errorf("audit: %+v", list)
	}
}
