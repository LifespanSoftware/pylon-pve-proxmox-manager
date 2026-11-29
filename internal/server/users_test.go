package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
)

func TestRootBlockedOnCustomDomain(t *testing.T) {
	e := newEnv(t)
	_ = e.cfg.Update(func(c *config.Config) error { c.PVE.Node = "pve1"; return nil })
	_ = os.WriteFile(filepath.Join(e.dir, "hosts"), []byte("127.0.0.1 localhost\n10.0.0.11 pve1.lan pve1\n"), 0o644)

	local := []string{"localhost:8443", "10.0.0.11:8443", "[fd00::11]:8443", "pve1:8443", "pve1.lan", "PVE1.LAN."}
	for _, h := range local {
		e.host = h
		e.login("root@pam")
	}
	custom := []string{"pylon.example.com", "pve1.example.com", "backup.home.lan:8443"}
	for _, h := range custom {
		e.host = h
		w := e.do("POST", "/api/login", "", map[string]string{"username": "root", "realm": "pam", "password": "demo"})
		if w.Code != 403 || !strings.Contains(w.Body.String(), "rootBlocked") {
			t.Errorf("root on %s: %d %s", h, w.Code, w.Body)
		}
		e.login("operator@pve") // named accounts still work
	}

	// Through a proxy: X-Forwarded-Host wins, and a Cloudflare tunnel always counts.
	e.host = "10.0.0.11:8443"
	e.headers = map[string]string{"X-Forwarded-Host": "pylon.example.com"}
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "demo"}); w.Code != 403 {
		t.Errorf("forwarded host: %d", w.Code)
	}
	e.headers = map[string]string{"Cf-Connecting-Ip": "203.0.113.9"}
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "demo"}); w.Code != 403 {
		t.Errorf("cloudflare tunnel: %d", w.Code)
	}
	e.headers = nil

	// An extra local name, then allowing root everywhere.
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.LocalNames = []string{"backup.home.lan"}; return nil })
	e.host = "backup.home.lan:8443"
	c := e.login("root@pam")
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.LocalNames = nil; return nil })
	if w := e.do("GET", "/api/me", c, nil); w.Code != 401 {
		t.Errorf("root session on a now-custom domain should end: %d", w.Code)
	}
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.AllowRootOnCustomDomain = true; return nil })
	e.host = "pylon.example.com"
	e.login("root@pam")

	var info struct{ RootBlocked bool }
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.AllowRootOnCustomDomain = false; return nil })
	_ = json.Unmarshal(e.do("GET", "/api/login-info", "", nil).Body.Bytes(), &info)
	if !info.RootBlocked {
		t.Error("login-info should say root is blocked here")
	}

	// Root can't save settings that would block itself on the address it's using.
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.AllowRootOnCustomDomain = true; return nil })
	rc := e.login("root@pam")
	if w := e.do("PUT", "/api/settings", rc, map[string]any{"allowRootOnCustomDomain": false}); w.Code != 400 || !strings.Contains(w.Body.String(), "sign you out") {
		t.Errorf("self-lockout: %d %s", w.Code, w.Body)
	}
	e.host = "10.0.0.11"
	rc = e.login("root@pam")
	if w := e.do("PUT", "/api/settings", rc, map[string]any{"allowRootOnCustomDomain": false, "localNames": []string{" Pve.Home.Lan. "}}); w.Code != 200 {
		t.Errorf("from the IP: %d %s", w.Code, w.Body)
	}
	if a := e.cfg.Get().Access; a.AllowRootOnCustomDomain || len(a.LocalNames) != 1 || a.LocalNames[0] != "pve.home.lan" {
		t.Errorf("access settings: %+v", a)
	}
}

type usersResp struct {
	Users []userView `json:"users"`
}

func (e *testEnv) users(cookie string) map[string]userView {
	var r usersResp
	_ = json.Unmarshal(e.do("GET", "/api/users", cookie, nil).Body.Bytes(), &r)
	out := map[string]userView{}
	for _, u := range r.Users {
		out[u.UserID] = u
	}
	return out
}

func TestUsers(t *testing.T) {
	e := newEnv(t)
	root := e.login("root@pam")
	op := e.login("operator@pve")

	u := e.users(root)
	if u["root@pam"].Role != "admin" || u["operator@pve"].Role != "operator" || u["viewer@pve"].Role != "viewer" || !u["root@pam"].IsYou {
		t.Fatalf("seeded users: %+v", u)
	}
	if w := e.do("GET", "/api/users", op, nil); w.Code != 403 {
		t.Fatalf("operator listing users: %d", w.Code)
	}

	// Create an administrator, who can then sign in on a custom domain.
	if w := e.do("POST", "/api/users", root, map[string]any{"username": "alice", "password": "short", "role": "admin"}); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	if w := e.do("POST", "/api/users", root, map[string]any{"username": "root", "password": "long enough", "role": "admin"}); w.Code != 400 {
		t.Fatalf("root name: %d", w.Code)
	}
	if w := e.do("POST", "/api/users", root, map[string]any{"username": "alice", "password": "correct horse", "role": "admin", "email": "a@example.com"}); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	e.host = "pylon.example.com"
	w := e.do("POST", "/api/login", "", map[string]string{"username": "alice", "realm": "pve", "password": "correct horse"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"configure":true`) || !strings.Contains(w.Body.String(), `"users":true`) {
		t.Fatalf("alice login on custom domain: %d %s", w.Code, w.Body)
	}
	alice := w.Result().Cookies()[0].Value
	e.host = "10.0.0.11"

	// Change a role: the old Pylon role is replaced, not added to.
	if w := e.do("PUT", "/api/users/viewer@pve", alice, map[string]any{"role": "operator", "firstname": "Vic"}); w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	u = e.users(alice)
	if v := u["viewer@pve"]; v.Role != "operator" || len(v.Other) != 0 || v.FirstName != "Vic" {
		t.Fatalf("viewer after update: %+v", v)
	}

	// Guard rails.
	for name, c := range map[string]struct {
		method, path string
		body         any
	}{
		"own role":     {"PUT", "/api/users/alice@pve", map[string]any{"role": "viewer"}},
		"disable self": {"PUT", "/api/users/alice@pve", map[string]any{"enabled": false}},
		"root role":    {"PUT", "/api/users/root@pam", map[string]any{"role": "viewer"}},
		"delete self":  {"DELETE", "/api/users/alice@pve", nil},
		"delete root":  {"DELETE", "/api/users/root@pam", nil},
		"pam password": {"POST", "/api/users/root@pam/password", map[string]any{"password": "whatever123", "confirmPassword": "correct horse"}},
	} {
		if w := e.do(c.method, c.path, alice, c.body); w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}

	// Disabling someone signs them out of Pylon.
	if w := e.do("PUT", "/api/users/operator@pve", alice, map[string]any{"enabled": false}); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", op, nil); w.Code != 401 {
		t.Errorf("disabled user's session: %d", w.Code)
	}

	// Password change needs your own password.
	if w := e.do("POST", "/api/users/viewer@pve/password", alice, map[string]any{"password": "new password", "confirmPassword": "wrong"}); w.Code == 200 {
		t.Error("wrong confirmation accepted")
	}
	if w := e.do("POST", "/api/users/viewer@pve/password", alice, map[string]any{"password": "new password", "confirmPassword": "correct horse"}); w.Code != 200 {
		t.Fatalf("password: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/login", "", map[string]string{"username": "viewer@pve", "password": "new password"}); w.Code != 200 {
		t.Errorf("login with new password: %d", w.Code)
	}

	if w := e.do("DELETE", "/api/users/viewer@pve", alice, nil); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, ok := e.users(alice)["viewer@pve"]; ok {
		t.Error("viewer still listed")
	}

	var list []AuditEntry
	_ = json.Unmarshal(e.do("GET", "/api/audit?action=user", alice, nil).Body.Bytes(), &list)
	var got []string
	for _, x := range list {
		got = append(got, x.Action+" "+x.Object)
	}
	want := "user.delete viewer@pve|user.password viewer@pve|user.password viewer@pve|user.update operator@pve|user.update viewer@pve|user.create alice@pve"
	if strings.Join(got, "|") != want {
		t.Errorf("audit:\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "audit.jsonl"))
	if strings.Contains(string(raw), "correct horse") || strings.Contains(string(raw), "new password") {
		t.Error("a password reached the audit log")
	}
}
