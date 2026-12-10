package totp

import (
	"strings"
	"testing"
	"time"
)

func TestRFC6238(t *testing.T) {
	// RFC 6238 appendix B, SHA-1 seed "12345678901234567890", last 6 digits.
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		if got, _ := Code(secret, time.Unix(ts, 0)); got != want {
			t.Errorf("t=%d: %s, want %s", ts, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	c, _ := Code(secret, now.Add(-30*time.Second))
	if !Valid(secret, c, now) || Valid(secret, "000000", now) {
		t.Error("Valid")
	}
}

func TestURIAndQR(t *testing.T) {
	s := NewSecret()
	u := URI("Pylon (pve1)", "alice@pve", s)
	if SecretOf(u) != s || !strings.HasPrefix(u, "otpauth://totp/") {
		t.Fatalf("uri %s", u)
	}
	svg, err := QRSVG(u)
	if err != nil || !strings.HasPrefix(svg, "<svg") {
		t.Fatalf("qr: %v", err)
	}
}
