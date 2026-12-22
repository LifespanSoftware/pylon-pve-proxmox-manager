package server

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

func allowRequests(e *testEnv) {
	_ = e.cfg.Update(func(c *config.Config) error {
		c.Connector.Enabled, c.Connector.AllowRequests = true, true
		return nil
	})
}

func toolNames(t *testing.T, m *mcpClient) string {
	t.Helper()
	out, _ := m.rpc(t, "tools/list", nil)
	names := ","
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		names += x.(map[string]any)["name"].(string) + ","
	}
	return names
}

func TestStandardToolNames(t *testing.T) {
	e := newEnv(t)
	m := grantToken(e)
	_ = e.cfg.Update(func(c *config.Config) error { c.Connector.AllowRequests = false; return nil })
	names := toolNames(t, m)
	for _, n := range []string{"error_groups", "server_log", "notifications", "probe", "list_change_requests"} {
		if !strings.Contains(names, ","+n+",") {
			t.Errorf("%s is missing while requests are off: %s", n, names)
		}
	}
	for _, n := range []string{"remember", "request_maintenance", "request_feature_flag", "list_requests"} {
		if strings.Contains(names, ","+n+",") {
			t.Errorf("%s is listed while requests are off", n)
		}
	}
	allowRequests(e)
	names = toolNames(t, m)
	for _, n := range []string{"remember", "request_maintenance", "request_feature_flag"} {
		if !strings.Contains(names, ","+n+",") {
			t.Errorf("%s is missing while requests are on: %s", n, names)
		}
	}
	// The earlier name still answers.
	if r, ok := m.call(t, "list_requests", nil); !ok || r["requests"] == nil {
		t.Fatalf("list_requests: %v", r)
	}
}

func TestErrorGroupsAndNotifications(t *testing.T) {
	e := newEnv(t)
	m := grantToken(e)
	e.srv.Errors.Record(errlogEntry("Host cleanup", "disk is full"))
	e.srv.Errors.Record(errlogEntry("Host cleanup", "disk is full"))
	id := e.srv.Errors.Record(errlogEntry("Target checks", "bucket not found"))
	e.srv.Errors.Resolve([]string{id}, true, "root@pam")

	r, ok := m.call(t, "error_groups", nil)
	groups, _ := r["groups"].([]any)
	if !ok || len(groups) != 1 || groups[0].(map[string]any)["count"] != 2.0 || groups[0].(map[string]any)["status"] != "open" {
		t.Fatalf("open groups: %v", r)
	}
	if r, _ := m.call(t, "error_groups", map[string]any{"status": "resolved"}); len(r["groups"].([]any)) != 1 || strings.Contains(mustJSON(r), "root@pam") {
		t.Fatalf("resolved groups: %v", r)
	}
	if _, ok := m.call(t, "error_groups", map[string]any{"status": "maybe"}); ok {
		t.Fatal("a made-up status was accepted")
	}
	if _, ok := m.call(t, "error_details", map[string]any{"id": groups[0].(map[string]any)["id"]}); !ok {
		t.Fatal("a group's id doesn't work in error_details")
	}

	e.srv.alerts.mu.Lock()
	e.srv.alerts.list = []*alert{{ID: "a", Key: "a", Title: "Storage nearly full", Level: "warn", Time: time.Now()},
		{ID: "b", Key: "b", Title: "Backup failed", Level: "err", Time: time.Now(), Read: true}}
	e.srv.alerts.mu.Unlock()
	if r, _ := m.call(t, "notifications", nil); r["unread"] != 1.0 || len(r["notifications"].([]any)) != 2 {
		t.Fatalf("notifications: %v", r)
	}
	if r, _ := m.call(t, "notifications", map[string]any{"unread_only": true}); len(r["notifications"].([]any)) != 1 || !strings.Contains(mustJSON(r), "Storage nearly full") {
		t.Fatalf("unread: %v", r)
	}
}

func TestServerLogTool(t *testing.T) {
	was := ServerLog
	ServerLog = &LogBuffer{}
	CaptureLog(io.Discard)
	defer func() { ServerLog = was; log.SetOutput(os.Stderr) }()

	log.Printf("Pylon listening on https://0.0.0.0:8443")
	log.Printf("login failed for jane@pve from 203.0.113.7")
	log.Printf("http: TLS handshake error from [2001:db8::7]:5123: EOF")
	log.Printf("can't send: Authorization: Bearer abcdefghijklmnop password=hunter2 https://me:pw@smtp.example PVEAPIToken=root@pam!x=1234")

	e := newEnv(t)
	m := grantToken(e)
	r, ok := m.call(t, "server_log", nil)
	if !ok {
		t.Fatalf("server_log: %v", r)
	}
	all := mustJSON(r["lines"])
	for _, secret := range []string{"jane", "203.0.113.7", "2001:db8", "abcdefghijklmnop", "hunter2", "me:pw", "1234"} {
		if strings.Contains(all, secret) {
			t.Errorf("%q is in the log: %s", secret, all)
		}
	}
	if !strings.Contains(all, "login failed for [user] from [address]") || !strings.Contains(all, "0.0.0.0:8443") {
		t.Errorf("lines lost their meaning: %s", all)
	}
	if lines := r["lines"].([]any); !strings.HasPrefix(lines[0].(map[string]any)["text"].(string), "can't send") {
		t.Errorf("not newest first: %s", all)
	}
	if r, _ := m.call(t, "server_log", map[string]any{"level": "info"}); len(r["lines"].([]any)) != 1 {
		t.Errorf("info lines: %v", r)
	}
	if r, _ := m.call(t, "server_log", map[string]any{"query": "HANDSHAKE"}); len(r["lines"].([]any)) != 1 {
		t.Errorf("search: %v", r)
	}
	for range logKeep + 50 {
		log.Print("filler")
	}
	if _, kept := ServerLog.list("", "", time.Time{}, 1); kept != logKeep {
		t.Errorf("kept %d lines", kept)
	}
}

func TestMaintenanceAndFeatureRequests(t *testing.T) {
	e := newEnv(t)
	allowRequests(e)
	admin := e.login("root@pam")
	m := grantToken(e)
	approve := func(r map[string]any) {
		t.Helper()
		id := r["request"].(map[string]any)["id"].(string)
		if w := e.do("POST", "/api/connector/requests/"+id+"/approve", admin, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"done"`) {
			t.Fatalf("approve: %d %s", w.Code, w.Body)
		}
	}
	r, ok := m.call(t, "request_maintenance", map[string]any{"enabled": true, "message": "Moving the NAS", "reason": "asked to"})
	if !ok || e.cfg.Get().Maintenance.Enabled {
		t.Fatalf("maintenance changed before approval, or was refused: %v", r)
	}
	approve(r)
	if mt := e.cfg.Get().Maintenance; !mt.Enabled || mt.Message != "Moving the NAS" || mt.Since.IsZero() || !strings.Contains(mt.By, "claude") {
		t.Fatalf("maintenance: %+v", mt)
	}
	if _, ok := m.call(t, "request_maintenance", map[string]any{"enabled": true, "reason": "again"}); ok {
		t.Fatal("asked to turn on what is on")
	}
	r, _ = m.call(t, "request_maintenance", map[string]any{"enabled": false, "reason": "done"})
	approve(r)
	if e.cfg.Get().Maintenance.Enabled {
		t.Fatal("maintenance is still on")
	}
	if _, ok := m.call(t, "request_maintenance", map[string]any{"reason": "which way?"}); ok {
		t.Fatal("a request without enabled was accepted")
	}

	r, ok = m.call(t, "request_feature_flag", map[string]any{"feature": "library", "enabled": false, "reason": "not used"})
	if !ok || !e.srv.on("library") {
		t.Fatalf("feature changed before approval, or was refused: %v", r)
	}
	approve(r)
	if e.srv.on("library") {
		t.Fatal("the feature is still on")
	}
	if r, ok := m.call(t, "request_feature_flag", map[string]any{"feature": "nope", "enabled": true, "reason": "x"}); ok || !strings.Contains(r["error"].(string), "library") {
		t.Fatalf("unknown feature: %v", r)
	}
}

func TestProbeAndRemember(t *testing.T) {
	var got map[string]any
	refuse := false
	bank := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		got["path"] = r.URL.Path
		_, _ = w.Write([]byte(`{}`))
	}))
	defer bank.Close()
	e := newEnv(t)
	allowRequests(e)
	m := grantToken(e)

	r, ok := m.call(t, "probe", map[string]any{"check": map[string]any{"kind": "state", "source": "maintenance", "checks": []map[string]any{{"path": "enabled", "op": "falsy"}}}})
	if !ok || r["saved"] != false || r["result"] == nil {
		t.Fatalf("probe: %v", r)
	}
	if _, ok := m.call(t, "probe", map[string]any{"check": map[string]any{"kind": "shell"}}); ok {
		t.Fatal("probe took a check of an unknown kind")
	}

	if r, ok := m.call(t, "remember", map[string]any{"content": "Backups run after 2am"}); ok || !strings.Contains(r["error"].(string), "isn't set up") {
		t.Fatalf("remember without a bank: %v", r)
	}
	t.Setenv("KNOWLEDGE_BANK_URL", bank.URL)
	t.Setenv("KNOWLEDGE_BANK_KEY", "kb_pylon_test")
	if r, ok := m.call(t, "remember", map[string]any{"content": "Backups run after 2am", "kind": "preference"}); !ok || got["path"] != "/api/remember" || got["kind"] != "preference" || got["topic"] != "pylon" {
		t.Fatalf("remember: %v, bank got %v", r, got)
	}
	for _, bad := range []map[string]any{{"content": "jane@pve likes it"}, {"content": ""}, {"content": "x", "kind": "gossip"}} {
		if _, ok := m.call(t, "remember", bad); ok {
			t.Errorf("remember kept %v", bad)
		}
	}
	refuse = true
	if r, ok := m.call(t, "remember", map[string]any{"content": "Another"}); ok || !strings.Contains(r["error"].(string), "didn't keep") {
		t.Fatalf("a refusal was reported as kept: %v", r)
	}
}
