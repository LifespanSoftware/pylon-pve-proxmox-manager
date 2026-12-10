package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/updates"
)

func decodeBody[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return v
}

func TestSignedInDevices(t *testing.T) {
	e := newEnv(t)
	e.headers = map[string]string{"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0"}
	here := e.login("root@pam")
	e.headers = map[string]string{"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"}
	phone := e.login("root@pam")
	e.headers = nil
	op := e.login("operator@pve")

	list := decodeBody[[]sessionView](t, e.do("GET", "/api/me/sessions", here, nil))
	if len(list) != 2 || !list[0].Current || list[0].Device != "Firefox on Windows" || list[1].Device != "Safari on iPhone" {
		t.Fatalf("my sessions: %+v", list)
	}
	// Someone else's session can't be ended from "my sessions".
	opList := decodeBody[[]sessionView](t, e.do("GET", "/api/me/sessions", op, nil))
	if w := e.do("DELETE", "/api/me/sessions/"+opList[0].ID, here, nil); w.Code != 404 {
		t.Fatalf("ending another user's session: %d", w.Code)
	}
	// Sign out other devices: the phone goes, this one stays.
	if w := e.do("POST", "/api/me/sessions/others", here, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"signedOut":1`) {
		t.Fatalf("others: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", phone, nil); w.Code != 401 {
		t.Fatalf("phone still signed in: %d", w.Code)
	}
	if w := e.do("GET", "/api/me", here, nil); w.Code != 200 {
		t.Fatalf("this device signed out: %d", w.Code)
	}
	// Admins see everyone's and can end one; the operator can't see the list.
	if w := e.do("GET", "/api/sessions", op, nil); w.Code != 403 {
		t.Fatalf("operator sees all sessions: %d", w.Code)
	}
	all := decodeBody[[]sessionView](t, e.do("GET", "/api/sessions", here, nil))
	if len(all) != 2 {
		t.Fatalf("all sessions: %+v", all)
	}
	if w := e.do("DELETE", "/api/sessions/"+opList[0].ID, here, nil); w.Code != 200 {
		t.Fatalf("end operator's: %d", w.Code)
	}
	if w := e.do("GET", "/api/me", op, nil); w.Code != 401 {
		t.Fatalf("operator still signed in: %d", w.Code)
	}
	// Sessions from before 0.8 get an id when loaded.
	e.restart()
	if l := decodeBody[[]sessionView](t, e.do("GET", "/api/me/sessions", here, nil)); len(l) != 1 || l[0].ID == "" {
		t.Fatalf("after restart: %+v", l)
	}
}

func TestMaintenanceMode(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	op := e.login("operator@pve")
	if w := e.do("PUT", "/api/maintenance", op, map[string]any{"enabled": true}); w.Code != 403 {
		t.Fatalf("operator turned it on: %d", w.Code)
	}
	if w := e.do("PUT", "/api/maintenance", admin, map[string]any{"enabled": true, "message": "Moving to new disks, back at 3pm."}); w.Code != 200 {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	w := e.do("GET", "/api/overview", op, nil)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Moving to new disks") || !strings.Contains(w.Body.String(), `"maintenance":true`) {
		t.Fatalf("operator during maintenance: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "viewer@pve", "password": "demo"}); w.Code != 503 {
		t.Fatalf("viewer sign-in during maintenance: %d", w.Code)
	}
	if w := e.do("GET", "/api/login-info", "", nil); !strings.Contains(w.Body.String(), "Moving to new disks") {
		t.Fatalf("login-info: %s", w.Body)
	}
	if w := e.do("GET", "/api/overview", admin, nil); w.Code != 200 {
		t.Fatalf("admin during maintenance: %d", w.Code)
	}
	_ = e.login("root@pam") // admins still sign in
	if w := e.do("PUT", "/api/maintenance", admin, map[string]any{"enabled": false}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := e.do("GET", "/api/overview", op, nil); w.Code != 200 {
		t.Fatalf("operator after maintenance: %d", w.Code)
	}
}

func TestFeatureFlags(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	if w := e.do("PUT", "/api/features", admin, map[string]bool{"nope": false}); w.Code != 400 {
		t.Fatalf("unknown flag: %d", w.Code)
	}
	if w := e.do("PUT", "/api/features", admin, map[string]bool{"library": false, "browser_errors": false}); w.Code != 200 {
		t.Fatalf("off: %d %s", w.Code, w.Body)
	}
	w := e.do("GET", "/api/library", admin, nil)
	if w.Code != 403 || !strings.Contains(w.Body.String(), `"featureOff":"library"`) {
		t.Fatalf("library while off: %d %s", w.Code, w.Body)
	}
	if me := e.do("GET", "/api/me", admin, nil); !strings.Contains(me.Body.String(), `"library":false`) {
		t.Fatalf("me: %s", me.Body)
	}
	e.do("POST", "/api/errors/client", admin, map[string]string{"message": "TypeError: x is undefined", "page": "#/guests"})
	if open, _ := e.srv.Errors.Counts(); open != 0 {
		t.Fatalf("browser error recorded while switched off: %d", open)
	}
	// Back to the default: nothing stored.
	e.do("PUT", "/api/features", admin, map[string]bool{"library": true, "browser_errors": true})
	if f := e.cfg.Get().Features; len(f) != 0 {
		t.Fatalf("defaults stored: %v", f)
	}
}

func TestAlerts(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	var mu sync.Mutex
	var sent []alert
	e.srv.alerts.send = func(a alert) ([]string, error) {
		mu.Lock()
		sent = append(sent, a)
		mu.Unlock()
		return []string{"push"}, nil
	}
	if w := e.do("PUT", "/api/alerts/settings", admin, map[string]any{"email": true, "emailTo": []string{"not-an-address"}}); w.Code != 400 {
		t.Fatalf("bad address: %d", w.Code)
	}
	if w := e.do("PUT", "/api/alerts/settings", admin, map[string]any{"ntfyUrl": "https://ntfy.example.com/pylon", "ntfyToken": "tk_secret"}); w.Code != 200 || strings.Contains(w.Body.String(), "tk_secret") {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	run := &backup.Run{ID: "r1", Kind: "backup", JobName: "Nightly", Status: "warning", Started: time.Now(),
		Guests: []*backup.GuestResult{{VMID: 100, Status: "ok"}, {VMID: 101, Status: "error", Error: "vzdump failed: no space left"}}}
	e.srv.alertRun(run)
	e.srv.alertRun(run) // the same run again: no second alert
	e.srv.Errors.Record(errlogEntry("Host cleanup on pve1", "permission denied"))
	list := decodeBody[struct {
		Alerts []alert `json:"alerts"`
		Unread int     `json:"unread"`
	}](t, e.do("GET", "/api/alerts", admin, nil))
	if list.Unread != 2 || len(list.Alerts) != 2 || list.Alerts[1].Title != "Backup “Nightly”: 1 of 2 failed" || list.Alerts[1].Count != 1 {
		t.Fatalf("alerts: %+v", list)
	}
	// Only failures go out unless warnings are asked for.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if len(sent) != 1 || !strings.Contains(sent[0].Title, "Host cleanup") {
		t.Fatalf("sent: %+v", sent)
	}
	mu.Unlock()
	if w := e.do("POST", "/api/alerts/read", admin, map[string]any{"all": true}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := e.do("GET", "/api/alerts?count=1", admin, nil); !strings.Contains(w.Body.String(), `"unread":0`) {
		t.Fatalf("after read: %s", w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "config.json")); strings.Contains(string(b), "tk_secret") {
		t.Fatal("ntfy token stored in the clear")
	}
}

func TestEmailSettingsKeepPassword(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	if w := e.do("PUT", "/api/email", admin, map[string]any{"host": "https://smtp.example.com", "from": "p@example.com"}); w.Code != 400 {
		t.Fatalf("URL as host: %d", w.Code)
	}
	if w := e.do("PUT", "/api/email", admin, map[string]any{"host": "smtp.example.com", "port": 587, "username": "u", "password": "pw1", "from": "Pylon <p@example.com>"}); w.Code != 200 || strings.Contains(w.Body.String(), "pw1") {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", "/api/email", admin, map[string]any{"host": "smtp.example.com", "port": 465, "security": "tls", "username": "u", "from": "p@example.com"}); !strings.Contains(w.Body.String(), `"hasPassword":true`) {
		t.Fatalf("password lost on save: %s", w.Body)
	}
	if c := e.cfg.Get().Email; c.Password != "pw1" || c.Security != "tls" {
		t.Fatalf("stored: %+v", c)
	}
}

// fakeMailbox accepts SMTP without TLS and keeps each message.
func fakeMailbox(t *testing.T) (port int, msgs chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs = make(chan string, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
				say("220 fake")
				var body strings.Builder
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
					case cmd == "DATA":
						say("354 go")
						for {
							l, err := r.ReadString('\n')
							if err != nil || l == ".\r\n" {
								break
							}
							body.WriteString(l)
						}
						say("250 ok")
					case cmd == "QUIT":
						say("221 bye")
						msgs <- body.String()
						return
					default:
						say("250 ok")
					}
				}
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, msgs
}

func TestInviteByEmail(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	in := map[string]any{"username": "newbie", "email": "newbie@example.com", "role": "viewer", "firstname": "Nia"}
	if w := e.do("POST", "/api/invites", admin, in); w.Code != 400 || !strings.Contains(w.Body.String(), "set up email") {
		t.Fatalf("without email: %d %s", w.Code, w.Body)
	}
	port, msgs := fakeMailbox(t)
	_ = e.cfg.Update(func(c *config.Config) error {
		c.Email = config.Email{Host: "127.0.0.1", Port: port, Security: "none", From: "pylon@example.com"}
		return nil
	})
	if w := e.do("POST", "/api/invites", admin, in); w.Code != 200 {
		t.Fatalf("invite: %d %s", w.Code, w.Body)
	}
	msg := <-msgs
	unfolded := strings.ReplaceAll(msg, "=\r\n", "")
	m := regexp.MustCompile(`#/invite/([0-9a-f]{64})`).FindStringSubmatch(unfolded)
	if m == nil || !strings.Contains(unfolded, "Hello Nia") {
		t.Fatalf("invite email:\n%s", msg)
	}
	tok := m[1]
	// Nobody can sign in with a guess before it's accepted.
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "newbie@pve", "password": "demo"}); w.Code == 200 {
		t.Fatal("signed in before accepting")
	}
	if w := e.do("GET", "/api/invite/"+tok, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"username":"newbie"`) {
		t.Fatalf("info: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/invite/"+tok, "", map[string]string{"password": "short"}); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	if w := e.do("POST", "/api/invite/"+tok, "", map[string]string{"password": "a-good-long-password"}); w.Code != 200 {
		t.Fatalf("accept: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "newbie@pve", "password": "a-good-long-password"}); w.Code != 200 {
		t.Fatalf("sign in after accepting: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/invite/"+tok, "", map[string]string{"password": "another-long-password"}); w.Code != 404 || !strings.Contains(w.Body.String(), "already used") {
		t.Fatalf("used twice: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "invites.json")); strings.Contains(string(b), tok) {
		t.Fatal("invites.json holds the token")
	}

	// Cancelling a waiting invite removes the account.
	in["username"], in["email"] = "later", "later@example.com"
	inv := decodeBody[invite](t, e.do("POST", "/api/invites", admin, in))
	<-msgs
	if w := e.do("DELETE", "/api/invites/"+inv.ID, admin, nil); w.Code != 200 {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/users", admin, nil); strings.Contains(w.Body.String(), "later@pve") {
		t.Fatal("cancelled invite's account still there")
	}
	// A mail server that refuses: no account is left behind.
	_ = e.cfg.Update(func(c *config.Config) error { c.Email.Port = 1; return nil })
	in["username"] = "nomail"
	if w := e.do("POST", "/api/invites", admin, in); w.Code != 502 {
		t.Fatalf("mail down: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/users", admin, nil); strings.Contains(w.Body.String(), "nomail@pve") {
		t.Fatal("account kept after the email failed")
	}
}

const testChangelog = `# Changelog

## [Unreleased]

### Added

- Things.

### Try it

- Open System → Scheduled jobs and find the Daily checklist,
  then press Run now.
- Open Settings → Email and send a test email.

## [0.7.0] - 2026-12-01

### Try it

- Old line.
`

// grantToken gives an MCP client a token without the OAuth dance.
func grantToken(e *testEnv) *mcpClient {
	tok := "test-access-token"
	st := e.srv.connector
	st.mu.Lock()
	st.Grants["g1"] = &grant{ID: "g1", ClientID: "c1", ClientName: "Claude", User: "root@pam", Created: time.Now(),
		AccessHash: tokenHash(tok), AccessExp: time.Now().Add(time.Hour)}
	st.mu.Unlock()
	_ = e.cfg.Update(func(c *config.Config) error { c.Connector.Enabled = true; c.Connector.AllowRequests = true; return nil })
	return &mcpClient{e: e, token: tok}
}

func TestChecklist(t *testing.T) {
	e := newEnv(t)
	e.srv.Changelog = testChangelog
	admin := e.login("root@pam")
	op := e.login("operator@pve")
	got := decodeBody[struct {
		Lines []checklistLine `json:"lines"`
	}](t, e.do("GET", "/api/checklist", op, nil))
	if len(got.Lines) != 3 || got.Lines[0].ID != "Unreleased#1" || !strings.HasSuffix(got.Lines[0].Text, "then press Run now.") || got.Lines[2].ID != "0.7.0#1" {
		t.Fatalf("lines: %+v", got.Lines)
	}
	if w := e.do("POST", "/api/checklist/mark", op, map[string]string{"id": "Unreleased#2", "mark": "pass"}); w.Code != 403 {
		t.Fatalf("operator marked: %d", w.Code)
	}
	if w := e.do("POST", "/api/checklist/mark", admin, map[string]string{"id": "Unreleased#2", "mark": "fail", "note": "no email set up"}); w.Code != 200 {
		t.Fatalf("mark: %d %s", w.Code, w.Body)
	}

	m := grantToken(e)
	// A check that covers the whole line passes it.
	res, ok := m.call(t, "save_check", map[string]any{"item_id": "Unreleased#1", "covers": "all",
		"check": map[string]any{"kind": "http", "requests": []map[string]any{{"path": "/api/scheduled", "contains": []string{"Daily checklist"}}}}})
	if !ok || res["saved"] != true || res["result"].(map[string]any)["ok"] != true {
		t.Fatalf("save http check: %v", res)
	}
	// Claude's finding sits beside the person's mark and doesn't replace it.
	if res, ok := m.call(t, "save_check", map[string]any{"item_id": "Unreleased#2", "result": "pass", "note": "sent one"}); !ok || res["recorded"] == nil {
		t.Fatalf("claude result: %v", res)
	}
	// A state check that can't hold yet, as a dry run.
	res, ok = m.call(t, "save_check", map[string]any{"item_id": "0.7.0#1", "dry_run": true, "covers": "part", "by_hand": "look at it",
		"check": map[string]any{"kind": "state", "source": "email", "checks": []map[string]any{{"path": "configured", "op": "truthy"}}}})
	if !ok || res["saved"] != false || res["result"].(map[string]any)["ok"] != false {
		t.Fatalf("dry run: %v", res)
	}
	if res, ok := m.call(t, "save_check", map[string]any{"item_id": "0.7.0#1", "check": map[string]any{"kind": "state", "source": "nope", "checks": []map[string]any{{"path": "x", "op": "exists"}}}}); ok {
		t.Fatalf("unknown source accepted: %v", res)
	}
	// Writes and secrets aren't reachable from an http check.
	if res, ok := m.call(t, "save_check", map[string]any{"item_id": "0.7.0#1", "covers": "all", "check": map[string]any{"kind": "http", "requests": []map[string]any{{"path": "/api/email", "status": 200}}}}); !ok || res["result"].(map[string]any)["ok"] != false {
		t.Fatalf("configure-only page from a check: %v", res)
	}

	list, _ := m.call(t, "checklist", map[string]any{"version": "Unreleased"})
	lines := list["lines"].([]any)
	l1, l2 := lines[0].(map[string]any), lines[1].(map[string]any)
	if l1["state"] != "pass" || l2["state"] != "fail" || l2["claude"].(map[string]any)["mark"] != "pass" || l2["mark"].(map[string]any)["mark"] != "fail" {
		t.Fatalf("checklist: %v", list)
	}
	if res, _ := m.call(t, "run_checks", nil); len(res["results"].(map[string]any)) != 2 {
		t.Fatalf("run_checks: %v", res)
	}
}

// fakeUpdater is a node with pylon-update installed and idle.
func fakeUpdater(t *testing.T, e *testEnv) *[]string {
	var calls []string
	var mu sync.Mutex
	e.srv.Systemd = &updates.Systemd{UnitDir: t.TempDir(), Updater: "/usr/local/sbin/pylon-update", Exec: func(_ context.Context, name string, args ...string) (string, error) {
		mu.Lock()
		calls = append(calls, name+" "+strings.Join(args, " "))
		mu.Unlock()
		switch {
		case len(args) > 1 && args[0] == "show" && strings.Contains(args[2], "LoadState"):
			return "loaded", nil
		case len(args) > 0 && args[0] == "is-active":
			return "inactive", nil
		case len(args) > 0 && args[0] == "is-enabled":
			return "enabled", nil
		}
		return "", nil
	}}
	return &calls
}

func TestGoBackToAVersion(t *testing.T) {
	e := newEnv(t)
	calls := fakeUpdater(t, e)
	admin := e.login("root@pam")
	dir := filepath.Join(e.dir, "versions")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.7.0"), []byte("x"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.7.0.schema"), []byte("1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.8.0"), []byte("x"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pylon-v0.8.0.schema"), []byte("2\n"), 0o600)

	m := grantToken(e)
	res, ok := m.call(t, "request_rollback", map[string]any{"version": "v0.7.0", "reason": "0.8 broke restores"})
	if !ok || res["request"].(map[string]any)["status"] != "pending" {
		t.Fatalf("request: %v", res)
	}
	id := res["request"].(map[string]any)["id"].(string)
	if w := e.do("POST", "/api/connector/requests/"+id+"/approve", admin, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(strings.Join(*calls, "\n"), "systemd-run --unit=pylon-update-now --collect --no-block --description=Pylon going back to v0.7.0 /usr/local/sbin/pylon-update --rollback v0.7.0") {
		t.Fatalf("calls:\n%s", strings.Join(*calls, "\n"))
	}

	// With an SMB target, 0.7.0 can't read the settings any more.
	_ = e.cfg.Update(func(c *config.Config) error {
		c.Targets = append(c.Targets, config.Target{ID: "nas", Name: "NAS", Kind: config.TargetSMB, Share: "//nas/backups"})
		return nil
	})
	w := e.do("POST", "/api/updates/rollback", admin, map[string]string{"version": "v0.7.0"})
	if w.Code != 409 || !strings.Contains(w.Body.String(), `the smb target \"NAS\" needs Pylon 0.8.0`) {
		t.Fatalf("refuse: %d %s", w.Code, w.Body)
	}
	if res, ok := m.call(t, "request_rollback", map[string]any{"version": "v0.7.0", "reason": "x"}); ok {
		t.Fatalf("claude may ask for a version that can't read the settings: %v", res)
	}
	if w := e.do("POST", "/api/updates/rollback", admin, map[string]string{"version": "v0.8.0"}); w.Code != 200 {
		t.Fatalf("0.8.0: %d %s", w.Code, w.Body)
	}
	st := decodeBody[map[string]any](t, e.do("GET", "/api/updates", admin, nil))
	vs := st["versions"].([]any)
	if len(vs) != 2 || st["when"] == nil {
		t.Fatalf("status: %v", st)
	}
	// Resume after going back.
	_ = os.WriteFile(filepath.Join(e.dir, "update-hold"), []byte("v0.8.0\n"), 0o600)
	if w := e.do("POST", "/api/updates/resume", admin, nil); w.Code != 200 || updates.Hold(e.dir) != "" {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", "/api/updates/schedule", admin, map[string]string{"time": "03:30", "zone": "Europe/London"}); w.Code != 200 {
		t.Fatalf("schedule: %d %s", w.Code, w.Body)
	}
	if w := e.srv.Systemd.When(); w.Time != "03:30" {
		t.Fatalf("time not set: %+v", w)
	}
}

func TestKnowledgeBankFeedback(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	bank := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&m)
		m["path"] = r.URL.Path
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"memories":[]}`))
	}))
	defer bank.Close()
	t.Setenv("KNOWLEDGE_BANK_URL", bank.URL)
	t.Setenv("KNOWLEDGE_BANK_KEY", "kb_pylon_test")
	e := newEnv(t)
	admin := e.login("root@pam")
	if w := e.do("GET", "/api/knowledge-bank", admin, nil); !strings.Contains(w.Body.String(), `"from":"environment"`) {
		t.Fatalf("kb: %s", w.Body)
	}
	if w := e.do("POST", "/api/knowledge-bank/test", admin, nil); w.Code != 200 {
		t.Fatalf("test: %d %s", w.Code, w.Body)
	}
	_ = e.cfg.Update(func(c *config.Config) error {
		c.Jobs = []config.Job{{ID: "nightly", Name: "Nightly", Enabled: true, Schedule: "30 2 * * *", TargetID: "t"}}
		return nil
	})
	m := grantToken(e)
	res, _ := m.call(t, "request_job_enabled", map[string]any{"job_id": "nightly", "enabled": false, "reason": "it keeps failing"})
	id := res["request"].(map[string]any)["id"].(string)
	e.do("POST", "/api/connector/requests/"+id+"/reject", admin, nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[1]["path"] != "/api/feedback" || got[1]["approved"] != false || !strings.Contains(got[1]["content"].(string), "Turn off backup job") {
		t.Fatalf("sent to the bank: %v", got)
	}
}

func errlogEntry(where, msg string) errlog.Entry {
	return errlog.Entry{Source: errlog.Job, Where: where, Message: msg}
}
