package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
)

type mcpClient struct {
	e     *testEnv
	token string
}

func (m *mcpClient) rpc(t *testing.T, method string, params any) (map[string]any, int) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if m.token != "" {
		r.Header.Set("Authorization", "Bearer "+m.token)
	}
	r.Host = m.e.host
	w := httptest.NewRecorder()
	m.e.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out, w.Code
}

// call runs a tool and returns its JSON result (or the error text).
func (m *mcpClient) call(t *testing.T, tool string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	out, code := m.rpc(t, "tools/call", map[string]any{"name": tool, "arguments": args})
	if code != 200 {
		t.Fatalf("%s: %d %v", tool, code, out)
	}
	res := out["result"].(map[string]any)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if res["isError"] == true {
		return map[string]any{"error": text}, false
	}
	var v map[string]any
	_ = json.Unmarshal([]byte(text), &v)
	return v, true
}

func form(e *testEnv, path string, v url.Values) (map[string]any, int) {
	r := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Host = e.host
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out, w.Code
}

// connect runs Claude's side of the OAuth flow, with admin approving.
func connect(t *testing.T, e *testEnv, adminCookie string) (access, refresh, clientID string) {
	t.Helper()
	redirect := "https://claude.ai/api/mcp/auth_callback"
	w := e.do("POST", "/oauth/register", "", map[string]any{"client_name": "Claude", "redirect_uris": []string{redirect}})
	if w.Code != 201 {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &reg)

	verifier := "a-long-random-code-verifier-0123456789-abcdefghijklmnop"
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {redirect}, "state": {"xyz"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	w = e.do("GET", "/oauth/authorize?"+q.Encode(), "", nil)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, "/#/connect/") {
		t.Fatalf("authorize: %d %q %s", w.Code, loc, w.Body)
	}
	id := strings.TrimPrefix(loc, "/#/connect/")
	if w := e.do("GET", "/api/oauth/consent/"+id, adminCookie, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Claude") {
		t.Fatalf("consent info: %d %s", w.Code, w.Body)
	}
	w = e.do("POST", "/api/oauth/decide", adminCookie, map[string]any{"id": id, "allow": true})
	var dec struct{ Redirect string }
	_ = json.Unmarshal(w.Body.Bytes(), &dec)
	back, _ := url.Parse(dec.Redirect)
	if w.Code != 200 || back.Query().Get("state") != "xyz" || back.Query().Get("code") == "" || !strings.HasPrefix(dec.Redirect, redirect) {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}
	code := back.Query().Get("code")

	// A wrong verifier fails, and burns the code.
	if _, c := form(e, "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {reg.ClientID}, "code_verifier": {"wrong"}}); c != 400 {
		t.Fatalf("wrong verifier: %d", c)
	}
	return "", "", reg.ClientID
}

func TestClaudeConnector(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")

	// Off by default: no registration.
	if w := e.do("POST", "/oauth/register", "", map[string]any{"redirect_uris": []string{"https://claude.ai/cb"}}); w.Code != 403 {
		t.Fatalf("register while off: %d", w.Code)
	}
	_ = e.cfg.Update(func(c *config.Config) error {
		c.Connector.Enabled = true
		c.Jobs = []config.Job{{ID: "nightly", Name: "Nightly", Enabled: true, Schedule: "30 2 * * *", TargetID: "t"}}
		return nil
	})

	// Discovery: /mcp without a token points at the metadata.
	m := &mcpClient{e: e}
	if _, code := m.rpc(t, "initialize", map[string]any{}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	w := e.do("GET", "/.well-known/oauth-authorization-server", "", nil)
	if !strings.Contains(w.Body.String(), `"code_challenge_methods_supported":["S256"]`) {
		t.Fatalf("metadata: %s", w.Body)
	}

	// The flow, then the real token exchange.
	connect(t, e, admin) // proves a burnt code can't be reused below
	redirect := "https://claude.ai/api/mcp/auth_callback"
	w = e.do("POST", "/oauth/register", "", map[string]any{"client_name": "Claude", "redirect_uris": []string{redirect}})
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &reg)
	verifier := "another-long-random-code-verifier-0123456789-abcdefghij"
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {redirect},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	loc := e.do("GET", "/oauth/authorize?"+q.Encode(), "", nil).Header().Get("Location")
	w = e.do("POST", "/api/oauth/decide", admin, map[string]any{"id": strings.TrimPrefix(loc, "/#/connect/"), "allow": true})
	var dec struct{ Redirect string }
	_ = json.Unmarshal(w.Body.Bytes(), &dec)
	back, _ := url.Parse(dec.Redirect)
	tok, code := form(e, "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")},
		"redirect_uri": {redirect}, "client_id": {reg.ClientID}, "code_verifier": {verifier}})
	if code != 200 || tok["access_token"] == nil || tok["refresh_token"] == nil {
		t.Fatalf("token: %d %v", code, tok)
	}
	m.token = tok["access_token"].(string)

	// MCP: initialize, the tool list, and a few tools.
	out, code := m.rpc(t, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != 200 || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", code, out)
	}
	out, _ = m.rpc(t, "tools/list", nil)
	names := []string{}
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	list := strings.Join(names, ",")
	if !strings.Contains(list, "app_status") || strings.Contains(list, "request_run_job") {
		t.Fatalf("tools while requests are off: %s", list)
	}
	if st, ok := m.call(t, "app_status", nil); !ok || st["version"] == nil {
		t.Fatalf("app_status: %v", st)
	}
	if res, ok := m.call(t, "request_run_job", map[string]any{"job_id": "nightly", "reason": "x"}); ok || !strings.Contains(res["error"].(string), "is off") {
		t.Fatalf("request while off: %v", res)
	}

	// With requests on: a request waits for an admin.
	_ = e.cfg.Update(func(c *config.Config) error { c.Connector.AllowRequests = true; return nil })
	res, ok := m.call(t, "request_job_enabled", map[string]any{"job_id": "nightly", "enabled": false, "reason": "Noisy at night while the NAS is moved"})
	if !ok {
		t.Fatalf("request: %v", res)
	}
	reqID := res["request"].(map[string]any)["id"].(string)
	if j, _ := e.cfg.Get().Job("nightly"); !j.Enabled {
		t.Fatal("the job changed before an admin approved")
	}
	if w := e.do("POST", "/api/connector/requests/"+reqID+"/approve", admin, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if j, _ := e.cfg.Get().Job("nightly"); j.Enabled {
		t.Fatal("approved request wasn't applied")
	}
	if w := e.do("POST", "/api/connector/requests/"+reqID+"/approve", admin, nil); w.Code != 409 {
		t.Fatalf("approved twice: %d", w.Code)
	}
	// It's in the audit log as Claude's.
	if a, _ := m.call(t, "activity_log", map[string]any{"action": "connector"}); !strings.Contains(mustJSON(a), "claude (via root@pam)") {
		t.Fatalf("audit: %v", a)
	}
	// Suggestions.
	s, _ := m.call(t, "suggest_improvement", map[string]any{"title": "Warn before S3 fills", "detail": "Bucket quota alerts"})
	sid := s["suggestion"].(map[string]any)["id"].(string)
	if r, ok := m.call(t, "mark_suggestion_added", map[string]any{"id": sid, "note": "ROADMAP: host care"}); !ok || r["suggestion"].(map[string]any)["status"] != "added" {
		t.Fatalf("mark added: %v", r)
	}

	// Refresh rotates both tokens; the old refresh token stops working.
	tok2, code := form(e, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {reg.ClientID}})
	if code != 200 {
		t.Fatalf("refresh: %d %v", code, tok2)
	}
	if _, code := form(e, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}}); code != 400 {
		t.Fatalf("old refresh token reused: %d", code)
	}
	if _, code := m.rpc(t, "ping", nil); code != 401 {
		t.Fatalf("old access token still works: %d", code)
	}
	m.token = tok2["access_token"].(string)
	if _, code := m.rpc(t, "ping", nil); code != 200 {
		t.Fatalf("new access token: %d", code)
	}

	// Disconnect ends it at once.
	var cv struct {
		Clients []grantView `json:"clients"`
	}
	_ = json.Unmarshal(e.do("GET", "/api/connector", admin, nil).Body.Bytes(), &cv)
	if len(cv.Clients) != 1 {
		t.Fatalf("clients: %+v", cv.Clients)
	}
	e.do("DELETE", "/api/connector/clients/"+cv.Clients[0].ID, admin, nil)
	if _, code := m.rpc(t, "ping", nil); code != 401 {
		t.Fatalf("after disconnect: %d", code)
	}
}

func TestConsentNeedsAdmin(t *testing.T) {
	e := newEnv(t)
	_ = e.cfg.Update(func(c *config.Config) error { c.Connector.Enabled = true; return nil })
	// Sessions are made by login; take root's and drop its rights.
	c := e.login("root@pam")
	e.srv.mu.Lock()
	for _, ss := range e.srv.sessions {
		ss.Rights.Configure = false
	}
	e.srv.mu.Unlock()
	redirect := "https://claude.ai/cb"
	w := e.do("POST", "/oauth/register", "", map[string]any{"redirect_uris": []string{redirect}})
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &reg)
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {redirect}, "code_challenge": {"abc"}, "code_challenge_method": {"S256"}}
	loc := e.do("GET", "/oauth/authorize?"+q.Encode(), "", nil).Header().Get("Location")
	if w := e.do("POST", "/api/oauth/decide", c, map[string]any{"id": strings.TrimPrefix(loc, "/#/connect/"), "allow": true}); w.Code != 403 {
		t.Fatalf("non-admin approved a connection: %d %s", w.Code, w.Body)
	}
	// A redirect URI that isn't the client's is never used.
	q.Set("redirect_uri", "https://evil.example/cb")
	if w := e.do("GET", "/oauth/authorize?"+q.Encode(), "", nil); w.Code != 400 {
		t.Fatalf("foreign redirect: %d", w.Code)
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
