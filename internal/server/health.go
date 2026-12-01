package server

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
)

// health serves GET /health without a sign-in, for uptime monitors: 200 and
// "ok" when Pylon can write its data directory and reach the Proxmox API,
// 503 and "degraded" otherwise. It names what failed but never shows
// settings, paths or errors' details.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	checks := map[string]string{"dataDir": "ok", "pve": "ok"}
	ok := true
	if s.DataDir != "" {
		f, err := os.CreateTemp(s.DataDir, ".health-*")
		if err != nil {
			checks["dataDir"], ok = "not writable", false
		} else {
			f.Close()
			_ = os.Remove(f.Name())
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	// Any HTTP answer means the API is up (without a sign-in it says 401).
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.PVE.Base+"/api2/json/version", nil)
	if resp, err := s.PVE.HTTP.Do(req); err != nil {
		checks["pve"], ok = "unreachable", false
	} else {
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			checks["pve"], ok = "error", false
		}
	}
	out := map[string]any{"status": "ok", "version": backup.Version, "checks": checks, "time": time.Now().UTC()}
	code := http.StatusOK
	if !ok {
		out["status"], code = "degraded", http.StatusServiceUnavailable
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code, out)
}
