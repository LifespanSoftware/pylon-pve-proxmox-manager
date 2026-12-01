package server

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The audit log records who did what: logins, changes to targets, jobs and
// settings, backups and restores started by hand, and deletions. It is kept
// as JSON lines in audit.jsonl, newest last, trimmed to auditKeep entries.
const auditKeep = 5000

type AuditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	Action string    `json:"action"`           // e.g. "job.update"
	Object string    `json:"object,omitempty"` // what it was done to, e.g. `job "Nightly"`
	Detail string    `json:"detail,omitempty"`
	OK     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
	Remote string    `json:"remote,omitempty"`
}

type auditLog struct {
	path    string
	mu      sync.Mutex
	entries []AuditEntry // oldest first
	lines   int          // lines in the file, to know when to compact it
}

func openAudit(dataDir string) *auditLog {
	a := &auditLog{}
	if dataDir == "" {
		return a
	}
	a.path = filepath.Join(dataDir, "audit.jsonl")
	f, err := os.Open(a.path)
	if err != nil {
		return a
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e AuditEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			a.entries = append(a.entries, e)
			a.lines++
		}
	}
	if len(a.entries) > auditKeep {
		a.entries = append([]AuditEntry(nil), a.entries[len(a.entries)-auditKeep:]...)
	}
	return a
}

func (a *auditLog) add(e AuditEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	if len(a.entries) > auditKeep {
		a.entries = append([]AuditEntry(nil), a.entries[len(a.entries)-auditKeep:]...)
	}
	if a.path == "" {
		return
	}
	if a.lines >= 2*auditKeep {
		a.rewriteLocked()
		return
	}
	b, _ := json.Marshal(e)
	f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err == nil {
		a.lines++
	}
}

// rewriteLocked replaces the file with just the kept entries.
func (a *auditLog) rewriteLocked() {
	var sb strings.Builder
	for _, e := range a.entries {
		b, _ := json.Marshal(e)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	tmp := a.path + ".tmp"
	if os.WriteFile(tmp, []byte(sb.String()), 0o600) == nil && os.Rename(tmp, a.path) == nil {
		a.lines = len(a.entries)
	}
}

// list returns matching entries, newest first.
func (a *auditLog) list(match func(AuditEntry) bool, limit int) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []AuditEntry{}
	for i := len(a.entries) - 1; i >= 0 && len(out) < limit; i-- {
		if match(a.entries[i]) {
			out = append(out, a.entries[i])
		}
	}
	return out
}

func remoteIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// audit records one action. err is the action's outcome (nil = it worked).
func (s *Server) audit(r *http.Request, user, action, object, detail string, err error) {
	e := AuditEntry{Time: time.Now().UTC(), User: user, Action: action, Object: object, Detail: detail, OK: err == nil, Remote: clientIP(r)}
	if err != nil {
		e.Error = err.Error()
	}
	s.Audit.add(e)
}

// listAudit serves GET /api/audit?user=&action=&q=&failed=1&limit=&format=csv.
// action matches a prefix ("job" finds job.create, job.update, ...).
func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, _ *session) {
	q := r.URL.Query()
	user, action, failed := q.Get("user"), q.Get("action"), q.Get("failed") == "1"
	text := strings.ToLower(strings.TrimSpace(q.Get("q")))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > auditKeep {
		limit = 500
	}
	if q.Get("format") == "csv" {
		limit = auditKeep
	}
	list := s.Audit.list(func(e AuditEntry) bool {
		if user != "" && e.User != user {
			return false
		}
		if action != "" && e.Action != action && !strings.HasPrefix(e.Action, action+".") {
			return false
		}
		if failed && e.OK {
			return false
		}
		if text != "" && !strings.Contains(strings.ToLower(e.User+" "+e.Action+" "+e.Object+" "+e.Detail+" "+e.Error+" "+e.Remote), text) {
			return false
		}
		return true
	}, limit)
	if q.Get("format") != "csv" {
		writeJSON(w, http.StatusOK, list)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="pylon-audit.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"time", "user", "action", "object", "detail", "result", "error", "remote"})
	for _, e := range list {
		res := "ok"
		if !e.OK {
			res = "failed"
		}
		_ = cw.Write([]string{e.Time.Format(time.RFC3339), e.User, e.Action, csvSafe(e.Object), csvSafe(e.Detail), res, csvSafe(e.Error), e.Remote})
	}
	cw.Flush()
}

// csvSafe stops spreadsheet apps treating a cell as a formula.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
