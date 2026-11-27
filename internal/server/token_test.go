package server

import (
	"context"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

func TestParseToken(t *testing.T) {
	ok := []struct{ id, secret, want string }{
		{"root@pam!pylon", "0f1e2d3c-aaaa-bbbb-cccc-1234567890ab", "root@pam!pylon=0f1e2d3c-aaaa-bbbb-cccc-1234567890ab"},
		{" root@pam!pylon ", " abc-123 ", "root@pam!pylon=abc-123"},              // stray spaces from copying
		{"root@pam!pylon=abc-123", "", "root@pam!pylon=abc-123"},                 // combined form in one box
		{"PVEAPIToken=backup@pve!pylon-1.x=abc", "", "backup@pve!pylon-1.x=abc"}, // header form
	}
	for _, c := range ok {
		got, err := parseToken(c.id, c.secret)
		if err != nil || got != c.want {
			t.Errorf("parseToken(%q, %q) = %q, %v; want %q", c.id, c.secret, got, err, c.want)
		}
	}
	bad := map[string][2]string{
		"short token name only (what Proxmox's own field wants)": {"pylon", "abc"},
		"missing secret":           {"root@pam!pylon", ""},
		"name starts with a digit": {"root@pam!1pylon", "abc"},
		"no realm":                 {"root!pylon", "abc"},
		"secret with a space":      {"root@pam!pylon", "abc def"},
	}
	for name, c := range bad {
		if _, err := parseToken(c[0], c[1]); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := parseToken("pylon", "abc"); err == nil || !strings.Contains(err.Error(), "root@pam!pylon") {
		t.Errorf("short name should explain the full ID format, got %v", err)
	}
}

func TestCheckToken(t *testing.T) {
	s := &Server{PVE: pve.New(demo.NewPVE().Start(), false)}
	ctx := context.Background()
	if w, err := s.checkToken(ctx, "root@pam!pylon=good"); err != nil || w != "" {
		t.Fatalf("good token: warning %q, err %v", w, err)
	}
	if _, err := s.checkToken(ctx, "root@pam!pylon=wrong"); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("wrong secret: %v", err)
	}
	w, err := s.checkToken(ctx, "root@pam!privsep=good")
	if err != nil || !strings.Contains(w, "Privilege Separation") {
		t.Fatalf("privilege-separated token: warning %q, err %v", w, err)
	}
}
