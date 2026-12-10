package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/totp"
)

func TestTwoStepSignIn(t *testing.T) {
	e := newEnv(t)
	op := e.login("operator@pve")

	// Set up an authenticator app: a secret and QR code, confirmed with a code.
	var n struct{ Secret, URI, QR string }
	w := e.do("POST", "/api/me/tfa/totp/new", op, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &n)
	if n.Secret == "" || !strings.HasPrefix(n.QR, "<svg") {
		t.Fatalf("new: %s", w.Body)
	}
	if w := e.do("POST", "/api/me/tfa/totp", op, map[string]string{"secret": n.Secret, "code": "000000", "password": "demo"}); w.Code == 200 {
		t.Fatal("a wrong code was accepted")
	}
	code, _ := totp.Code(n.Secret, time.Now())
	if w := e.do("POST", "/api/me/tfa/totp", op, map[string]string{"secret": n.Secret, "code": code, "password": "wrong"}); w.Code == 200 || !strings.Contains(w.Body.String(), "password") {
		t.Fatalf("a wrong password was accepted: %s", w.Body)
	}
	if w := e.do("POST", "/api/me/tfa/totp", op, map[string]string{"secret": n.Secret, "code": code, "password": "demo"}); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var rec struct{ Codes []string }
	w = e.do("POST", "/api/me/tfa/recovery", op, map[string]string{"password": "demo"})
	_ = json.Unmarshal(w.Body.Bytes(), &rec)
	if len(rec.Codes) != 10 {
		t.Fatalf("recovery: %s", w.Body)
	}

	// Signing in now asks for a code; a wrong one fails, the app's code or a
	// recovery code (once) works.
	login := func(otp string) (int, string) {
		w := e.do("POST", "/api/login", "", map[string]string{"username": "operator@pve", "password": "demo", "otp": otp})
		return w.Code, w.Body.String()
	}
	if c, b := login(""); c != 401 || !strings.Contains(b, "needOTP") {
		t.Fatalf("no code: %d %s", c, b)
	}
	if c, b := login("123456"); c != 401 || !strings.Contains(b, "didn't work") {
		t.Fatalf("wrong code: %d %s", c, b)
	}
	code, _ = totp.Code(n.Secret, time.Now())
	if c, b := login(code); c != 200 {
		t.Fatalf("app code: %d %s", c, b)
	}
	if c, b := login(rec.Codes[0]); c != 200 {
		t.Fatalf("recovery code: %d %s", c, b)
	}
	if c, _ := login(rec.Codes[0]); c != 401 {
		t.Fatal("a recovery code worked twice")
	}

	// The users page shows who has it; an admin resets it with their own password.
	admin := e.login("root@pam")
	w = e.do("GET", "/api/users/tfa", admin, nil)
	var sum map[string]tfaSummary
	_ = json.Unmarshal(w.Body.Bytes(), &sum)
	if s := sum["operator@pve"]; !s.Enabled || s.TOTP != 1 || !s.Recovery {
		t.Fatalf("summary: %s", w.Body)
	}
	if w := e.do("POST", "/api/users/operator@pve/tfa/reset", admin, map[string]string{"confirmPassword": "nope"}); w.Code == 200 {
		t.Fatal("reset with a wrong password")
	}
	if w := e.do("POST", "/api/users/operator@pve/tfa/reset", admin, map[string]string{"confirmPassword": "demo"}); w.Code != 200 {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if c, b := login(""); c != 200 {
		t.Fatalf("after reset, password alone should work: %d %s", c, b)
	}
	if !strings.Contains(e.do("GET", "/api/audit", admin, nil).Body.String(), "tfa.reset") {
		t.Fatal("reset not audited")
	}
	// Only admins may reset.
	if w := e.do("POST", "/api/users/viewer@pve/tfa/reset", op, map[string]string{"confirmPassword": "demo"}); w.Code != 403 {
		t.Fatalf("operator reset someone: %d", w.Code)
	}
}
