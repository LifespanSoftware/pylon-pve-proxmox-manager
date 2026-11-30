package updates

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		cur, cand string
		want      bool
	}{
		{"v0.3.0", "v0.4.0", true}, {"v0.3.0", "v0.3.1", true}, {"v0.9.0", "v0.10.0", true}, {"v1.0.0", "v0.10.0", false},
		{"v0.4.0", "v0.4.0", false}, {"dev", "v0.4.0", false}, {"v0.3.0-4-gabc", "v0.3.0", false}, {"v0.3.0", "", false},
	}
	for _, c := range cases {
		if got := Newer(c.cur, c.cand); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.cur, c.cand, got)
		}
	}
	if IsRelease("dev") || IsRelease("v0.3.0-4-gabc") || !IsRelease("v0.3.0") {
		t.Error("IsRelease")
	}
}

func TestCheckerCaches(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"tag_name":"v0.4.0","name":"0.4.0","html_url":"https://x/v0.4.0","body":"### Added\n- Nodes","published_at":"2026-12-01T10:00:00Z"}`))
	}))
	defer srv.Close()
	c := &Checker{APIURL: srv.URL, HTTP: srv.Client(), TTL: time.Hour}
	r, _, err := c.Latest(context.Background(), false)
	if err != nil || r.Tag != "v0.4.0" || !strings.Contains(r.Notes, "Nodes") {
		t.Fatalf("%+v %v", r, err)
	}
	_, _, _ = c.Latest(context.Background(), false)
	if calls.Load() != 1 {
		t.Errorf("not cached: %d calls", calls.Load())
	}
	_, _, _ = c.Latest(context.Background(), true)
	if calls.Load() != 2 {
		t.Errorf("refresh didn't fetch: %d calls", calls.Load())
	}
}

func TestSystemd(t *testing.T) {
	var ran []string
	s := &Systemd{Updater: "/usr/local/sbin/pylon-update", Exec: func(_ context.Context, name string, args ...string) (string, error) {
		cmd := name + " " + strings.Join(args, " ")
		ran = append(ran, cmd)
		switch {
		case strings.Contains(cmd, "LoadState"):
			return "loaded", nil
		case strings.Contains(cmd, "is-enabled"):
			return "enabled", nil
		case strings.Contains(cmd, "NextElapseUSecRealtime"):
			return "Tue 2026-12-01 05:31:12 UTC", nil
		case strings.Contains(cmd, "is-active pylon-update.service"):
			return "inactive", nil
		case strings.Contains(cmd, "is-active pylon-update-now"):
			return "activating", nil
		}
		return "", nil
	}}
	ctx := context.Background()
	if !s.Managed(ctx) || !s.TimerEnabled(ctx) || !s.Running(ctx) {
		t.Fatal("managed / enabled / running")
	}
	if n := s.NextRun(ctx); n == nil || n.UTC().Hour() != 5 || n.Minute() != 31 {
		t.Fatalf("next run: %v", n)
	}
	_ = s.Start(ctx, true)
	_ = s.SetTimer(ctx, false)
	all := strings.Join(ran, "\n")
	if !strings.Contains(all, "systemd-run --unit=pylon-update-now --collect --no-block") || !strings.Contains(all, "pylon-update --force") ||
		!strings.Contains(all, "systemctl disable --now pylon-update.timer") {
		t.Errorf("commands:\n%s", all)
	}
}
