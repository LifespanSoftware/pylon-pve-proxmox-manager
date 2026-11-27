// Package server is Pylon's HTTP layer: login (via Proxmox tickets), a proxy
// to the PVE API for the UI, the S3 backup API, and the embedded web app.
package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

//go:embed all:dist
var distFS embed.FS

type session struct {
	auth     pve.Auth
	user     string
	admin    bool
	issued   time.Time
	lastSeen time.Time
}

type Server struct {
	Cfg   *config.Store
	PVE   *pve.Client
	Run   *backup.Runner
	Sched *backup.Scheduler
	Demo  bool

	mu       sync.Mutex
	sessions map[string]*session
	proxy    *httputil.ReverseProxy
}

const cookieName = "pylon_session"

func New(cfg *config.Store, client *pve.Client, run *backup.Runner, sched *backup.Scheduler) *Server {
	s := &Server{Cfg: cfg, PVE: client, Run: run, Sched: sched, sessions: map[string]*session{}}
	target, _ := url.Parse(client.Base)
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/api2/json" + strings.TrimPrefix(pr.In.URL.Path, "/api/pve")
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Authorization")
			if a, ok := pr.In.Context().Value(authKey{}).(pve.Auth); ok {
				a.Apply(pr.Out)
			}
		},
		Transport: client.HTTP.Transport,
	}
	go s.reap()
	return s
}

type authKey struct{}

func (s *Server) reap() {
	for range time.Tick(5 * time.Minute) {
		s.mu.Lock()
		for id, ss := range s.sessions {
			if time.Since(ss.lastSeen) > 8*time.Hour || time.Since(ss.issued) > 24*time.Hour {
				delete(s.sessions, id)
			}
		}
		s.mu.Unlock()
	}
}

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.logout)
	m.HandleFunc("GET /api/me", s.authed(s.me))
	m.Handle("/api/pve/", s.authed(s.pveProxy))

	m.HandleFunc("GET /api/overview", s.authed(s.overview))
	m.HandleFunc("GET /api/settings", s.authed(s.getSettings))
	m.HandleFunc("PUT /api/settings", s.admin(s.putSettings))

	m.HandleFunc("GET /api/targets", s.authed(s.listTargets))
	m.HandleFunc("POST /api/targets", s.admin(s.saveTarget))
	m.HandleFunc("PUT /api/targets/{id}", s.admin(s.saveTarget))
	m.HandleFunc("DELETE /api/targets/{id}", s.admin(s.deleteTarget))
	m.HandleFunc("POST /api/targets/test", s.admin(s.testTarget))
	m.HandleFunc("GET /api/targets/{id}/backups", s.authed(s.listBackups))
	m.HandleFunc("GET /api/targets/{id}/manifest", s.authed(s.getManifest))
	m.HandleFunc("DELETE /api/targets/{id}/backups", s.admin(s.deleteBackup))

	m.HandleFunc("GET /api/jobs", s.authed(s.listJobs))
	m.HandleFunc("POST /api/jobs", s.admin(s.saveJob))
	m.HandleFunc("PUT /api/jobs/{id}", s.admin(s.saveJob))
	m.HandleFunc("DELETE /api/jobs/{id}", s.admin(s.deleteJob))
	m.HandleFunc("POST /api/jobs/{id}/run", s.admin(s.runJob))

	m.HandleFunc("GET /api/runs", s.authed(s.listRuns))
	m.HandleFunc("GET /api/runs/{id}", s.authed(s.getRun))
	m.HandleFunc("POST /api/runs/{id}/cancel", s.admin(s.cancelRun))
	m.HandleFunc("DELETE /api/runs/{id}", s.admin(s.deleteRun))
	m.HandleFunc("POST /api/runs/delete-failed", s.admin(s.deleteFailedRuns))
	m.HandleFunc("GET /api/backup-options", s.authed(s.backupOptions))
	m.HandleFunc("GET /api/schedule/preview", s.authed(s.schedulePreview))
	m.HandleFunc("POST /api/restore", s.admin(s.restore))
	m.HandleFunc("POST /api/backup-now", s.admin(s.backupNow))
	m.HandleFunc("POST /api/keys/generate", s.admin(s.genKey))

	m.Handle("/", s.static())
	return securityHeaders(m)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) static() http.Handler {
	sub, _ := fs.Sub(distFS, "dist")
	files := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if f, err := sub.Open(p); err == nil {
				f.Close()
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		// SPA fallback
		b, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "web UI not built: run `make web`", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})
}

// ---- auth ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	var ae *pve.APIError
	if errors.As(err, &ae) && code == http.StatusBadGateway {
		code = ae.Status
		if code == 401 {
			code = 403 // keep the UI session; the PVE action itself was refused
		}
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func (s *Server) session(r *http.Request) (*session, string) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sessions[c.Value]
	if ss == nil {
		return nil, ""
	}
	ss.lastSeen = time.Now()
	return ss, c.Value
}

// renew refreshes the PVE ticket (valid 2h) by logging in with the ticket itself.
func (s *Server) renew(ctx context.Context, ss *session) {
	if time.Since(ss.issued) < time.Hour || ss.auth.APIToken != "" {
		return
	}
	a, err := s.PVE.Login(ctx, ss.user, ss.auth.Ticket, "")
	if err != nil {
		return
	}
	s.mu.Lock()
	ss.auth, ss.issued = a, time.Now()
	s.mu.Unlock()
}

func (s *Server) authed(h func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ss, _ := s.session(r)
		if ss == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not logged in"})
			return
		}
		// CSRF: state-changing calls must carry a custom header, which a
		// cross-site form cannot set (and SameSite=Strict blocks the cookie anyway).
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Pylon") != "1" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing X-Pylon header"})
			return
		}
		s.renew(r.Context(), ss)
		h(w, r, ss)
	}
}

func (s *Server) admin(h func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request, ss *session) {
		if !ss.admin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "needs Sys.Modify on / in Proxmox"})
			return
		}
		h(w, r, ss)
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Realm    string `json:"realm"`
		OTP      string `json:"otp"`
	}
	if err := decode(r, &in); err != nil || in.Username == "" {
		writeErr(w, http.StatusBadRequest, errors.New("username and password required"))
		return
	}
	user := in.Username
	if !strings.Contains(user, "@") {
		realm := in.Realm
		if realm == "" {
			realm = "pam"
		}
		user += "@" + realm
	}
	a, err := s.PVE.Login(r.Context(), user, in.Password, in.OTP)
	if errors.Is(err, pve.ErrNeedTFA) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "two-factor code required", "needOTP": true})
		return
	}
	if err != nil {
		log.Printf("login failed for %s from %s", user, r.RemoteAddr)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "login failed"})
		return
	}
	var perms map[string]map[string]int
	_ = s.PVE.Do(r.Context(), a, http.MethodGet, "/access/permissions", url.Values{"path": {"/"}}, &perms)
	admin := perms["/"]["Sys.Modify"] == 1

	id := config.NewID(32)
	s.mu.Lock()
	s.sessions[id] = &session{auth: a, user: a.Username, admin: admin, issued: time.Now(), lastSeen: time.Now()}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: id, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: 24 * 3600})
	writeJSON(w, http.StatusOK, map[string]any{"user": a.Username, "admin": admin})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if _, id := s.session(r); id != "" {
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, ss *session) {
	cfg := s.Cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{"user": ss.user, "admin": ss.admin, "node": cfg.PVE.Node,
		"version": backup.Version, "demo": s.Demo})
}

func (s *Server) pveProxy(w http.ResponseWriter, r *http.Request, ss *session) {
	s.mu.Lock()
	a := ss.auth
	s.mu.Unlock()
	r = r.WithContext(context.WithValue(r.Context(), authKey{}, a))
	s.proxy.ServeHTTP(w, r)
}
