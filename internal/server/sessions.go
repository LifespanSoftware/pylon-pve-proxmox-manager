package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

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
	Auth     pve.Auth  `json:"auth"`
	User     string    `json:"user"`
	Rights   Rights    `json:"rights"`
	Created  time.Time `json:"created"`  // login time; caps the session at maxAge
	TicketAt time.Time `json:"ticketAt"` // when Auth's ticket was issued or renewed
	LastSeen time.Time `json:"lastSeen"`
	Remote   string    `json:"remote,omitempty"`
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
