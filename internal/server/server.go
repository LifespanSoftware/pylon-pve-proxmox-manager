// Package server is Pylon's HTTP layer: login (via Proxmox tickets), a proxy
// to the PVE API for the UI, the S3 backup API, and the embedded web app.
package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/agent"
	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/updates"
)

//go:embed all:dist
var distFS embed.FS

type Server struct {
	Cfg   *config.Store
	PVE   *pve.Client
	Run   *backup.Runner
	Sched *backup.Scheduler
	Demo  bool
	// DataDir holds sessions.json and audit.jsonl. Empty keeps both in memory.
	DataDir string
	Audit   *auditLog
	// HostsFile overrides /etc/hosts when finding the node's own names (tests).
	HostsFile string
	// Hub dispatches work to agents on other nodes (nil: single node).
	Hub *agent.Hub
	// Fingerprint is the SHA-256 of this server's TLS certificate, which
	// agents pin when they pair.
	Fingerprint string
	// Updates checks GitHub for releases; Systemd runs the node's updater.
	// Either may be nil (tests, development).
	Updates *updates.Checker
	Systemd *updates.Systemd
	// Changelog is CHANGELOG.md, embedded at build time.
	Changelog string
	// Cleaner removes old logs and local backups on this node (nil: off).
	Cleaner   *cleanup.Cleaner
	cleanups  cleanupState
	transfers transferStore
	limits    *loginLimiter
	connector *connectorStore
	// Errors is the error log (System → Errors).
	Errors      *errlog.Log
	clientLimit *clientLimiter
	chores      housekeeping
	// lastUpdateErr is the time of the updater's last failure already in
	// the error log, so it's recorded once.
	lastUpdateErr time.Time
	// targetHealth caches S3 reachability for the Overview.
	targetHealth targetChecks
	alerts       *alertStore
	checks       *checklist
	invites      *inviteStore
	// baseURL is how people reach Pylon (from the last sign-in), for links
	// in alerts and invites.
	baseURL string

	mu       sync.Mutex
	saveMu   sync.Mutex          // serialises writes of sessions.json
	sessions map[string]*session // keyed by sessionKey(cookie)
	proxy    *httputil.ReverseProxy
}

const cookieName = "pylon_session"

func New(cfg *config.Store, client *pve.Client, run *backup.Runner, sched *backup.Scheduler) *Server {
	s := &Server{Cfg: cfg, PVE: client, Run: run, Sched: sched, sessions: map[string]*session{}}
	if run != nil {
		s.DataDir = run.DataDir
	}
	s.Audit = openAudit(s.DataDir)
	s.limits = openLimiter(s.DataDir)
	s.connector = openConnector(s.DataDir)
	s.Errors = errlog.Open(s.DataDir)
	s.alerts = openAlerts(s.DataDir)
	s.checks = openChecklist(s.DataDir)
	s.invites = openInvites(s.DataDir)
	s.Errors.OnNew = s.alertError
	s.clientLimit = newClientLimiter()
	if run != nil {
		run.OnFinished = func(r *backup.Run) {
			s.recordRun(r)
			s.alertRun(r)
		}
	}
	if sched != nil {
		sched.OnError = s.recordJob
	}
	s.loadSessions()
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

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", s.health)
	m.HandleFunc("GET /robots.txt", robotsTxt)
	// Claude connector: OAuth and MCP (their own auth, no session cookie).
	m.HandleFunc("GET /.well-known/oauth-protected-resource", s.protectedResource)
	m.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.protectedResource)
	m.HandleFunc("GET /.well-known/oauth-authorization-server", s.authServerMeta)
	m.HandleFunc("POST /oauth/register", s.register)
	m.HandleFunc("GET /oauth/authorize", s.authorize)
	m.HandleFunc("POST /oauth/token", s.token)
	m.HandleFunc("/mcp", s.mcp)
	m.HandleFunc("GET /api/oauth/consent/{id}", s.authed(s.consentInfo))
	m.HandleFunc("POST /api/oauth/decide", s.authed(s.decideConsent))
	m.HandleFunc("GET /api/connector", s.need("configure", s.getConnector))
	m.HandleFunc("PUT /api/connector", s.need("configure", s.putConnector))
	m.HandleFunc("DELETE /api/connector/clients/{id}", s.need("configure", s.disconnectClient))
	m.HandleFunc("POST /api/connector/requests/{id}/{decision}", s.need("configure", s.decideRequest))
	m.HandleFunc("PUT /api/connector/suggestions/{id}", s.need("configure", s.setSuggestion))
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.logout)
	m.HandleFunc("GET /api/login-info", s.loginInfo)
	m.HandleFunc("GET /api/me", s.authed(s.me))
	m.HandleFunc("GET /api/me/tfa", s.authed(s.getMyTFA))
	m.HandleFunc("POST /api/me/tfa/totp/new", s.authed(s.newTOTP))
	m.HandleFunc("POST /api/me/tfa/totp", s.authed(s.addTOTP))
	m.HandleFunc("POST /api/me/tfa/recovery", s.authed(s.newRecovery))
	m.HandleFunc("POST /api/me/tfa/remove", s.authed(s.removeMyTFA))
	m.HandleFunc("GET /api/me/sessions", s.authed(s.mySessions))
	m.HandleFunc("DELETE /api/me/sessions/{id}", s.authed(s.endMySession))
	m.HandleFunc("POST /api/me/sessions/others", s.authed(s.endOtherSessions))
	m.HandleFunc("GET /api/sessions", s.need("users", s.allSessions))
	m.HandleFunc("DELETE /api/sessions/{id}", s.need("users", s.endAnySession))
	m.HandleFunc("GET /api/alerts", s.authed(s.listAlerts))
	m.HandleFunc("POST /api/alerts/read", s.authed(s.readAlerts))
	m.HandleFunc("GET /api/alerts/settings", s.need("configure", s.getAlertSettings))
	m.HandleFunc("PUT /api/alerts/settings", s.need("configure", s.putAlertSettings))
	m.HandleFunc("POST /api/alerts/test", s.need("configure", s.testAlert))
	m.HandleFunc("GET /api/email", s.need("configure", s.getEmail))
	m.HandleFunc("PUT /api/email", s.need("configure", s.putEmail))
	m.HandleFunc("POST /api/email/test", s.need("configure", s.testEmail))
	m.HandleFunc("GET /api/knowledge-bank", s.need("configure", s.getKB))
	m.HandleFunc("PUT /api/knowledge-bank", s.need("configure", s.putKB))
	m.HandleFunc("POST /api/knowledge-bank/test", s.need("configure", s.testKB))
	m.HandleFunc("GET /api/features", s.authed(s.getFeatures))
	m.HandleFunc("PUT /api/features", s.need("configure", s.putFeatures))
	m.HandleFunc("GET /api/maintenance", s.authed(s.getMaintenance))
	m.HandleFunc("PUT /api/maintenance", s.need("configure", s.putMaintenance))
	m.HandleFunc("GET /api/checklist", s.authed(s.getChecklist))
	m.HandleFunc("POST /api/checklist/mark", s.need("configure", s.markChecklist))
	m.HandleFunc("POST /api/checklist/run", s.need("configure", s.runChecklist))
	m.HandleFunc("GET /api/invites", s.need("users", s.listInvites))
	m.HandleFunc("POST /api/invites", s.need("users", s.onlyIf("invites", s.createInvite)))
	m.HandleFunc("DELETE /api/invites/{id}", s.need("users", s.cancelInvite))
	m.HandleFunc("GET /api/invite/{token}", s.feature("invites", s.inviteInfo))
	m.HandleFunc("POST /api/invite/{token}", s.feature("invites", s.acceptInvite))
	m.Handle("/api/pve/", s.authed(s.pveProxy))

	m.HandleFunc("GET /api/overview", s.authed(s.overview))
	m.HandleFunc("GET /api/attention", s.authed(s.attention))
	m.HandleFunc("GET /api/changelog", s.authed(s.getChangelog))
	m.HandleFunc("GET /api/settings", s.authed(s.getSettings))
	m.HandleFunc("PUT /api/settings", s.need("configure", s.putSettings))
	m.HandleFunc("GET /api/audit", s.need("audit", s.listAudit))
	m.HandleFunc("GET /api/scheduled", s.authed(s.listScheduled))
	m.HandleFunc("POST /api/scheduled/{id}/run", s.authed(s.runScheduled))
	m.HandleFunc("GET /api/errors", s.need("audit", s.listErrors))
	m.HandleFunc("GET /api/errors/{id}", s.need("audit", s.getError))
	m.HandleFunc("POST /api/errors/resolve", s.need("configure", s.resolveErrors))
	m.HandleFunc("POST /api/errors/delete", s.need("configure", s.deleteErrors))
	m.HandleFunc("POST /api/errors/client", s.authed(s.clientError))

	m.HandleFunc("GET /api/nodes", s.authed(s.listNodes))
	m.HandleFunc("GET /api/updates", s.authed(s.getUpdates))
	m.HandleFunc("POST /api/updates/run", s.need("configure", s.runUpdate))
	m.HandleFunc("PUT /api/updates/auto", s.need("configure", s.setAutoUpdate))
	m.HandleFunc("PUT /api/updates/schedule", s.need("configure", s.setUpdateTime))
	m.HandleFunc("POST /api/updates/rollback", s.need("configure", s.rollbackUpdate))
	m.HandleFunc("POST /api/updates/resume", s.need("configure", s.resumeUpdates))
	m.HandleFunc("GET /api/updates/progress", s.authed(s.updateProgress))
	m.HandleFunc("GET /api/updates/backups/{name}", s.need("configure", s.downloadUpdateBackup))
	m.HandleFunc("GET /api/library", s.authed(s.onlyIf("library", s.listLibrary)))
	m.HandleFunc("GET /api/library/local", s.authed(s.onlyIf("library", s.localFiles)))
	m.HandleFunc("GET /api/library/where", s.authed(s.onlyIf("library", s.libraryWhere)))
	m.HandleFunc("POST /api/library/share", s.need("restore", s.onlyIf("library", s.shareLibrary)))
	m.HandleFunc("POST /api/library/dedupe", s.need("configure", s.onlyIf("library", s.dedupeNode)))
	m.HandleFunc("POST /api/library/upload", s.need("backup", s.onlyIf("library", s.libraryTransfer("upload"))))
	m.HandleFunc("POST /api/library/download", s.need("restore", s.onlyIf("library", s.libraryTransfer("download"))))
	m.HandleFunc("DELETE /api/library", s.need("configure", s.onlyIf("library", s.deleteLibraryFile)))
	m.HandleFunc("GET /api/hostconfig", s.authed(s.getHostBackup))
	m.HandleFunc("PUT /api/hostconfig", s.need("configure", s.putHostBackup))
	m.HandleFunc("POST /api/hostconfig/run", s.need("backup", s.runHostBackup))
	m.HandleFunc("GET /api/hostconfig/download", s.need("configure", s.downloadHostCopy))
	m.HandleFunc("DELETE /api/hostconfig", s.need("configure", s.deleteHostCopy))
	m.HandleFunc("GET /api/cleanup", s.need("configure", s.onlyIf("cleanup", s.getCleanup)))
	m.HandleFunc("PUT /api/cleanup", s.need("configure", s.onlyIf("cleanup", s.putCleanup)))
	m.HandleFunc("POST /api/cleanup/preview", s.need("configure", s.onlyIf("cleanup", s.cleanupRun(true))))
	m.HandleFunc("POST /api/cleanup/run", s.need("configure", s.onlyIf("cleanup", s.cleanupRun(false))))
	m.HandleFunc("POST /api/agents/pair-code", s.need("configure", s.newPairCode))
	m.HandleFunc("DELETE /api/agents/{id}", s.need("configure", s.removeAgent))
	if s.Hub != nil {
		s.Hub.OnPaired = s.onAgentPaired
		m.Handle("/agent/v1/", s.Hub.Handler())
	}

	m.HandleFunc("GET /api/users", s.need("users", s.listUsers))
	m.HandleFunc("POST /api/users", s.need("users", s.createUser))
	m.HandleFunc("PUT /api/users/{id}", s.need("users", s.updateUser))
	m.HandleFunc("DELETE /api/users/{id}", s.need("users", s.deleteUser))
	m.HandleFunc("POST /api/users/{id}/password", s.need("users", s.setPassword))
	m.HandleFunc("GET /api/users/tfa", s.need("users", s.usersTFA))
	m.HandleFunc("POST /api/users/{id}/tfa/reset", s.need("users", s.resetTFA))

	m.HandleFunc("GET /api/targets", s.authed(s.listTargets))
	m.HandleFunc("POST /api/targets", s.need("configure", s.saveTarget))
	m.HandleFunc("PUT /api/targets/{id}", s.need("configure", s.saveTarget))
	m.HandleFunc("DELETE /api/targets/{id}", s.need("configure", s.deleteTarget))
	m.HandleFunc("POST /api/targets/test", s.need("configure", s.testTarget))
	m.HandleFunc("GET /api/targets/{id}/backups", s.authed(s.listBackups))
	m.HandleFunc("GET /api/targets/{id}/manifest", s.authed(s.getManifest))
	m.HandleFunc("DELETE /api/targets/{id}/backups", s.need("configure", s.deleteBackup))
	m.HandleFunc("POST /api/targets/{id}/backups/download", s.need("restore", s.prepareDownload))
	m.HandleFunc("POST /api/targets/{id}/uploads", s.need("backup", s.prepareUpload))
	m.HandleFunc("GET /api/transfers/{token}", s.need("restore", s.download))
	m.HandleFunc("PUT /api/transfers/{token}", s.need("backup", s.upload))

	m.HandleFunc("GET /api/jobs", s.authed(s.listJobs))
	m.HandleFunc("POST /api/jobs", s.need("configure", s.saveJob))
	m.HandleFunc("PUT /api/jobs/{id}", s.need("configure", s.saveJob))
	m.HandleFunc("DELETE /api/jobs/{id}", s.need("configure", s.deleteJob))
	m.HandleFunc("POST /api/jobs/{id}/run", s.need("backup", s.runJob))

	m.HandleFunc("GET /api/runs", s.authed(s.listRuns))
	m.HandleFunc("GET /api/runs/{id}", s.authed(s.getRun))
	m.HandleFunc("POST /api/runs/{id}/cancel", s.need("backup", s.cancelRun))
	m.HandleFunc("DELETE /api/runs/{id}", s.need("configure", s.deleteRun))
	m.HandleFunc("POST /api/runs/delete-failed", s.need("configure", s.deleteFailedRuns))
	m.HandleFunc("GET /api/backup-options", s.authed(s.backupOptions))
	m.HandleFunc("GET /api/schedule/preview", s.authed(s.schedulePreview))
	m.HandleFunc("POST /api/restore", s.need("restore", s.restore))
	m.HandleFunc("POST /api/verify", s.need("backup", s.verify))
	m.HandleFunc("POST /api/backup-now", s.need("backup", s.backupNow))
	m.HandleFunc("POST /api/keys/generate", s.need("configure", s.genKey))

	m.Handle("/", s.static())
	return securityHeaders(s.recordErrors(m))
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Pylon has no public pages: everything is a sign-in or sits behind one.
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

// robotsTxt keeps every crawler out: Pylon has no public pages.
func robotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "User-agent: *\nDisallow: /\n")
}

// webDist replaces the embedded web UI in tests when it hasn't been built.
var webDist fs.FS

func (s *Server) static() http.Handler {
	sub := webDist
	if sub == nil {
		sub, _ = fs.Sub(distFS, "dist")
	}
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
	// An automatic checklist check, from inside Pylon: read-only.
	if ok, _ := r.Context().Value(checkUserKey{}).(bool); ok && r.Method == http.MethodGet {
		return &session{ID: "checklist", User: "checklist", Rights: Rights{Audit: true},
			Auth: pve.Auth{APIToken: s.Cfg.Get().PVE.APIToken}, Created: time.Now(), TicketAt: time.Now(), LastSeen: time.Now()}, ""
	}
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil, ""
	}
	key := sessionKey(c.Value)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sessions[key]
	if ss == nil {
		return nil, ""
	}
	if ss.expired(now) {
		delete(s.sessions, key)
		return nil, ""
	}
	ss.LastSeen = now
	return ss, key
}

// renew refreshes the PVE ticket (valid 2h) by logging in with the ticket
// itself, and re-reads the person's rights in case they changed in Proxmox.
func (s *Server) renew(ctx context.Context, ss *session) {
	s.mu.Lock()
	due := ss.Auth.APIToken == "" && time.Since(ss.TicketAt) >= ticketRenew
	user, ticket := ss.User, ss.Auth.Ticket
	s.mu.Unlock()
	if !due {
		return
	}
	a, err := s.PVE.Login(ctx, user, ticket, "")
	if err != nil {
		return
	}
	rights := s.lookupRights(ctx, a)
	s.mu.Lock()
	ss.Auth, ss.TicketAt, ss.Rights = a, time.Now(), rights
	s.mu.Unlock()
	s.saveSessions()
}

func (s *Server) authed(h func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ss, key := s.session(r)
		if ss == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not logged in"})
			return
		}
		// Root's session ends if root becomes blocked on this address (e.g.
		// the setting changed, or a proxy now sits in front).
		if s.rootBlocked(r, ss.User) {
			s.mu.Lock()
			delete(s.sessions, key)
			s.mu.Unlock()
			s.saveSessions()
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": rootBlockedMsg})
			return
		}
		// CSRF: state-changing calls must carry a custom header, which a
		// cross-site form cannot set (and SameSite=Strict blocks the cookie anyway).
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Pylon") != "1" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing X-Pylon header"})
			return
		}
		// Maintenance mode: only admins get in; the others see the message.
		s.mu.Lock()
		rights := ss.Rights
		s.mu.Unlock()
		if m, out := s.maintenanceFor(rights); out && ss.ID != "checklist" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": maintenanceMessage(m), "maintenance": true, "since": m.Since})
			return
		}
		s.renew(r.Context(), ss)
		h(w, r, ss)
	}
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
	// Checked before asking Proxmox, so root's password can't be tried here.
	if s.rootBlocked(r, user) {
		s.audit(r, user, "login", "", "", errors.New("root sign-in is turned off on custom domains ("+requestHost(r)+")"))
		writeJSON(w, http.StatusForbidden, map[string]any{"error": rootBlockedMsg, "rootBlocked": true})
		return
	}
	addr := clientIP(r)
	if who, wait := s.limits.blocked(user, addr); who != "" {
		s.audit(r, user, "login", "", "", errors.New("refused: too many failed sign-ins for "+who))
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": limitMessage(who, wait)})
		return
	}
	a, err := s.PVE.Login(r.Context(), user, in.Password, in.OTP)
	if errors.Is(err, pve.ErrNeedTFA) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "two-factor code required", "needOTP": true})
		return
	}
	if errors.Is(err, pve.ErrBadTFA) {
		log.Printf("two-step code failed for %s from %s", user, addr)
		s.limits.failed(user, addr)
		s.audit(r, user, "login", "", "", errors.New("wrong two-step code"))
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "that code didn't work: try the newest code from your app, or a recovery code", "needOTP": true})
		return
	}
	if err != nil {
		log.Printf("login failed for %s from %s", user, addr)
		s.limits.failed(user, addr)
		s.audit(r, user, "login", "", "", errors.New("login failed"))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "login failed"})
		return
	}
	s.limits.succeeded(user)
	rights := s.lookupRights(r.Context(), a)
	if m, out := s.maintenanceFor(rights); out {
		s.audit(r, a.Username, "login", "", "", errors.New("refused: Pylon is in maintenance mode"))
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": maintenanceMessage(m), "maintenance": true})
		return
	}

	cookie := config.NewID(32)
	now := time.Now()
	s.mu.Lock()
	s.sessions[sessionKey(cookie)] = &session{ID: config.NewID(8), Auth: a, User: a.Username, Rights: rights, Created: now, TicketAt: now,
		LastSeen: now, Remote: remoteIP(r), Agent: clipText(r.UserAgent(), 300)}
	s.baseURL = publicBase(r)
	s.mu.Unlock()
	s.saveSessions()
	s.audit(r, a.Username, "login", "", rights.Role(), nil)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: cookie, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: int(maxAge / time.Second)})
	writeJSON(w, http.StatusOK, map[string]any{"user": a.Username, "admin": rights.Configure, "rights": rights})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if ss, key := s.session(r); key != "" {
		s.mu.Lock()
		delete(s.sessions, key)
		s.mu.Unlock()
		s.saveSessions()
		s.audit(r, ss.User, "logout", "", "", nil)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, ss *session) {
	cfg := s.Cfg.Get()
	s.mu.Lock()
	rights := ss.Rights
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"user": ss.User, "admin": rights.Configure, "rights": rights,
		"role": rights.Role(), "privileges": RightPrivileges, "node": cfg.PVE.Node, "version": backup.Version, "demo": s.Demo,
		"host": requestHost(r), "customDomain": s.customDomain(r), "rootBlockedHere": s.rootBlockedHere(r),
		"isRoot": isRootUser(ss.User), "features": s.featureStates(), "maintenance": cfg.Maintenance.Enabled,
		"sessionId": ss.ID})
}

func (s *Server) pveProxy(w http.ResponseWriter, r *http.Request, ss *session) {
	s.mu.Lock()
	a := ss.Auth
	s.mu.Unlock()
	r = r.WithContext(context.WithValue(r.Context(), authKey{}, a))
	s.proxy.ServeHTTP(w, r)
}
