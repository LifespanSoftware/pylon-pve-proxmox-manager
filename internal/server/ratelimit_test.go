package server

import (
	"net/http/httptest"

	"github.com/pylon-ve/pylon/internal/config"
	"testing"
	"time"
)

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	try := func(user, pass string) int {
		return e.do("POST", "/api/login", "", map[string]string{"username": user, "password": pass}).Code
	}
	// A success clears the account's count.
	for i := 0; i < limitPerUser-1; i++ {
		if c := try("root@pam", "wrong"); c != 401 {
			t.Fatalf("attempt %d: %d", i, c)
		}
	}
	if c := try("root@pam", "demo"); c != 200 {
		t.Fatalf("right password: %d", c)
	}
	// Ten failures lock the account, even with the right password.
	for i := 0; i < limitPerUser; i++ {
		try("root@pam", "wrong")
	}
	w := e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "demo"})
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("locked account: %d %s", w.Code, w.Body)
	}
	// It survives a restart.
	e.restart()
	if c := try("root@pam", "demo"); c != 429 {
		t.Fatalf("after restart: %d", c)
	}
	// It ends after the lock time.
	e.srv.limits.now = func() time.Time { return time.Now().Add(limitLockFor + time.Minute) }
	if c := try("root@pam", "demo"); c != 200 {
		t.Fatalf("after the lock: %d", c)
	}
}

func TestLoginRateLimitPerAddress(t *testing.T) {
	e := newEnv(t)
	_ = e.cfg.Update(func(c *config.Config) error { c.Access.AllowRootOnCustomDomain = true; return nil })
	e.remote = "127.0.0.1:40000" // cloudflared on the node
	// Behind a tunnel on the node, the visitor's address is used, so other
	// visitors aren't locked out with the attacker.
	e.headers = map[string]string{"CF-Connecting-IP": "203.0.113.9"}
	for i := 0; i < limitPerAddr; i++ {
		e.do("POST", "/api/login", "", map[string]string{"username": "user" + string(rune('a'+i)) + "@pve", "password": "x"})
	}
	if c := e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "demo"}).Code; c != 429 {
		t.Fatalf("address not limited: %d", c)
	}
	e.headers = map[string]string{"CF-Connecting-IP": "198.51.100.7"}
	if c := e.do("POST", "/api/login", "", map[string]string{"username": "root@pam", "password": "demo"}).Code; c != 200 {
		t.Fatalf("another visitor was locked out: %d", c)
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "203.0.113.5, 10.0.0.2")
	if got := clientIP(r); got != "10.0.0.2" {
		t.Errorf("rightmost hop from a local proxy: %s", got)
	}
	r.Header.Set("CF-Connecting-IP", "198.51.100.1")
	if got := clientIP(r); got != "198.51.100.1" {
		t.Errorf("Cloudflare header: %s", got)
	}
	// From the internet, headers are ignored: they could be made up.
	r.RemoteAddr = "203.0.113.50:4000"
	if got := clientIP(r); got != "203.0.113.50" {
		t.Errorf("public peer: %s", got)
	}
}
