package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

// Session limits. A session ends after idleLimit without a request, or
// maxAge after login, whichever comes first. The PVE ticket inside it lasts
// ticketLife and is renewed after ticketRenew while the person is active.
const (
	idleLimit   = 8 * time.Hour
	maxAge      = 24 * time.Hour
	ticketLife  = 2 * time.Hour
	ticketRenew = time.Hour
)

type session struct {
	// ID names the session in the list of signed-in devices; it can't be
	// used to sign in (the cookie can, and only its hash is kept).
	ID       string    `json:"id"`
	Auth     pve.Auth  `json:"auth"`
	User     string    `json:"user"`
	Rights   Rights    `json:"rights"`
	Created  time.Time `json:"created"`  // login time; caps the session at maxAge
	TicketAt time.Time `json:"ticketAt"` // when Auth's ticket was issued or renewed
	LastSeen time.Time `json:"lastSeen"`
	Remote   string    `json:"remote,omitempty"`
	Agent    string    `json:"agent,omitempty"` // the browser's User-Agent
}

func (ss *session) expired(now time.Time) bool {
	if now.Sub(ss.LastSeen) > idleLimit || now.Sub(ss.Created) > maxAge {
		return true
	}
	// A dead ticket can't be renewed, so the session is useless.
	return ss.Auth.APIToken == "" && now.Sub(ss.TicketAt) > ticketLife
}

// sessionKey is what the session map and file are keyed by: a hash of the
// cookie value, so the file never holds a usable cookie.
func sessionKey(cookie string) string {
	h := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(h[:])
}

func (s *Server) sessionsFile() string {
	if s.DataDir == "" {
		return ""
	}
	return filepath.Join(s.DataDir, "sessions.json")
}

// loadSessions restores sessions saved by a previous Pylon process, so an
// update or restart doesn't log everyone out. Expired ones are dropped.
func (s *Server) loadSessions() {
	f := s.sessionsFile()
	if f == "" {
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return
	}
	var saved map[string]*session
	if json.Unmarshal(b, &saved) != nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	for k, ss := range saved {
		if ss != nil && !ss.expired(now) {
			if ss.ID == "" {
				ss.ID = config.NewID(8)
			}
			s.sessions[k] = ss
		}
	}
	s.mu.Unlock()
}

// saveSessions writes the live sessions to disk (0600: they hold PVE tickets).
func (s *Server) saveSessions() {
	f := s.sessionsFile()
	if f == "" {
		return
	}
	s.mu.Lock()
	b, err := json.Marshal(s.sessions)
	s.mu.Unlock()
	if err != nil {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	tmp := f + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, f)
	}
}

func (s *Server) reap() {
	for range time.Tick(5 * time.Minute) {
		s.reapOnce(time.Now())
	}
}

func (s *Server) reapOnce(now time.Time) {
	n := 0
	s.mu.Lock()
	for id, ss := range s.sessions {
		if ss.expired(now) {
			delete(s.sessions, id)
			n++
		}
	}
	s.mu.Unlock()
	s.saveSessions() // also keeps LastSeen on disk roughly current
	s.chores.record(schedSessions, now, nil, fmt.Sprintf("%d signed out, %d still signed in", n, s.sessionCount()))
}

func (s *Server) sessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// ---- signed-in devices ----

type sessionView struct {
	ID       string    `json:"id"`
	User     string    `json:"user"`
	Device   string    `json:"device"`
	Remote   string    `json:"remote,omitempty"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"lastSeen"`
	Current  bool      `json:"current"`
}

var (
	reEdge    = regexp.MustCompile(`Edg(?:A|iOS)?/`)
	reFirefox = regexp.MustCompile(`(?:Firefox|FxiOS)/`)
	reChrome  = regexp.MustCompile(`(?:Chrome|CriOS)/`)
	reSafari  = regexp.MustCompile(`Version/[\d.]+.*Safari/`)
)

// deviceName turns a User-Agent into "Firefox on Windows".
func deviceName(ua string) string {
	if ua == "" {
		return "Unknown device"
	}
	browser := "A browser"
	switch {
	case reEdge.MatchString(ua):
		browser = "Edge"
	case reFirefox.MatchString(ua):
		browser = "Firefox"
	case reChrome.MatchString(ua):
		browser = "Chrome"
	case reSafari.MatchString(ua):
		browser = "Safari"
	case len(ua) > 40:
		browser = ua[:40] + "…"
	default:
		browser = ua
	}
	system := ""
	switch {
	case strings.Contains(ua, "iPhone"):
		system = "iPhone"
	case strings.Contains(ua, "iPad"):
		system = "iPad"
	case strings.Contains(ua, "Android"):
		system = "Android"
	case strings.Contains(ua, "Windows"):
		system = "Windows"
	case strings.Contains(ua, "Mac OS X"), strings.Contains(ua, "Macintosh"):
		system = "Mac"
	case strings.Contains(ua, "CrOS"):
		system = "ChromeOS"
	case strings.Contains(ua, "Linux"):
		system = "Linux"
	}
	if system == "" {
		return browser
	}
	return browser + " on " + system
}

// sessionsOf lists signed-in sessions, newest activity first; user "" is everyone.
func (s *Server) sessionsOf(user, currentKey string) []sessionView {
	now := time.Now()
	s.mu.Lock()
	out := []sessionView{}
	for k, ss := range s.sessions {
		if (user != "" && ss.User != user) || ss.expired(now) {
			continue
		}
		out = append(out, sessionView{ID: ss.ID, User: ss.User, Device: deviceName(ss.Agent), Remote: ss.Remote,
			Created: ss.Created, LastSeen: ss.LastSeen, Current: k == currentKey})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Current != out[j].Current {
			return out[i].Current
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

// endSession signs out the session with id (of user, unless user is "").
func (s *Server) endSession(id, user string) (sessionView, bool) {
	s.mu.Lock()
	var found sessionView
	ok := false
	for k, ss := range s.sessions {
		if ss.ID == id && (user == "" || ss.User == user) {
			found = sessionView{ID: ss.ID, User: ss.User, Device: deviceName(ss.Agent), Remote: ss.Remote}
			delete(s.sessions, k)
			ok = true
			break
		}
	}
	s.mu.Unlock()
	if ok {
		s.saveSessions()
	}
	return found, ok
}

// GET /api/me/sessions: this person's signed-in devices.
func (s *Server) mySessions(w http.ResponseWriter, r *http.Request, ss *session) {
	_, key := s.session(r)
	writeJSON(w, http.StatusOK, s.sessionsOf(ss.User, key))
}

// DELETE /api/me/sessions/{id}: sign out one of your own devices.
func (s *Server) endMySession(w http.ResponseWriter, r *http.Request, ss *session) {
	v, ok := s.endSession(r.PathValue("id"), ss.User)
	var err error
	if !ok {
		err = errors.New("that device is already signed out")
	}
	s.audit(r, ss.User, "session.end", ss.User, v.Device+" "+v.Remote, err)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// POST /api/me/sessions/others: sign out everywhere but here.
func (s *Server) endOtherSessions(w http.ResponseWriter, r *http.Request, ss *session) {
	_, key := s.session(r)
	n := 0
	s.mu.Lock()
	for k, x := range s.sessions {
		if x.User == ss.User && k != key {
			delete(s.sessions, k)
			n++
		}
	}
	s.mu.Unlock()
	s.saveSessions()
	s.audit(r, ss.User, "session.end-others", ss.User, fmt.Sprintf("%d other device(s) signed out", n), nil)
	writeJSON(w, http.StatusOK, map[string]int{"signedOut": n})
}

// GET /api/sessions: everyone's sessions, for admins with the users right.
func (s *Server) allSessions(w http.ResponseWriter, r *http.Request, ss *session) {
	_, key := s.session(r)
	writeJSON(w, http.StatusOK, s.sessionsOf("", key))
}

// DELETE /api/sessions/{id}: sign out anyone's session.
func (s *Server) endAnySession(w http.ResponseWriter, r *http.Request, ss *session) {
	v, ok := s.endSession(r.PathValue("id"), "")
	var err error
	if !ok {
		err = errors.New("that session has already ended")
	}
	s.audit(r, ss.User, "session.end", v.User, v.Device+" "+v.Remote, err)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
