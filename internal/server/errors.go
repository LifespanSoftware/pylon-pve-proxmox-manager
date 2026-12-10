package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/errlog"
)

// The error log (System → Errors): Pylon's own failures, grouped. Server
// errors come from recordErrors (a panic or a 500 from one of Pylon's own
// handlers; Proxmox's answers passed through /api/pve are Proxmox's, not
// Pylon's), background work from failed runs and scheduled tasks, and
// browser errors from the web app (POST /api/errors/client).

// statusWriter remembers the status and the start of a 5xx body.
type statusWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	if w.status >= 500 && w.body.Len() < 2048 {
		w.body.Write(b[:min(len(b), 2048-w.body.Len())])
	}
	return w.ResponseWriter.Write(b)
}

// Flush and Unwrap keep streaming downloads and http.ResponseController working.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

var idInPath = regexp.MustCompile(`/[0-9a-f]{6,}(/|$)|/\d+(/|$)`)

// routeOf is the route a request matched, e.g. "POST /api/jobs/{id}/run".
func routeOf(r *http.Request) string {
	if r.Pattern != "" {
		if strings.Contains(r.Pattern, " ") {
			return r.Pattern
		}
		return r.Method + " " + r.Pattern
	}
	return r.Method + " " + idInPath.ReplaceAllString(r.URL.Path, "/{id}$1$2")
}

// recordErrors records panics and 500s from Pylon's own handlers.
func (s *Server) recordErrors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/pve/") {
			h.ServeHTTP(w, r) // Proxmox's own answers
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				stack := string(debug.Stack())
				log.Printf("panic in %s %s: %v\n%s", r.Method, r.URL.Path, p, stack)
				s.Errors.Record(errlog.Entry{Source: errlog.Server, Where: routeOf(r), Message: fmt.Sprintf("panic: %v", p),
					Stack: stack, Detail: r.Method + " " + r.URL.Path, User: s.userOf(r)})
				if !sw.wrote {
					writeJSON(sw, http.StatusInternalServerError, map[string]string{"error": "internal error (it's in System → Errors)"})
				}
				return
			}
			if sw.status == http.StatusInternalServerError {
				msg := strings.TrimSpace(sw.body.String())
				var e struct {
					Error string `json:"error"`
				}
				if json.Unmarshal(sw.body.Bytes(), &e) == nil && e.Error != "" {
					msg = e.Error
				}
				s.Errors.Record(errlog.Entry{Source: errlog.Server, Where: routeOf(r), Message: msg,
					Detail: r.Method + " " + r.URL.Path, User: s.userOf(r)})
			}
		}()
		h.ServeHTTP(sw, r)
	})
}

func (s *Server) userOf(r *http.Request) string {
	if ss, _ := s.session(r); ss != nil {
		return ss.User
	}
	return ""
}

// recordRun records a failed or partly failed run as a background error.
// Each guest's error is its own group, so "guest 101: disk full" and
// "guest 102: locked" are counted and resolved separately.
func (s *Server) recordRun(run *backup.Run) {
	if run.Status != "error" && run.Status != "warning" {
		return
	}
	where := run.Kind + ": " + run.JobName
	detail := fmt.Sprintf("run:%s (%s)", run.ID, run.Trigger)
	recorded := false
	for _, g := range run.Guests {
		if g.Status != "error" || g.Error == "" {
			continue
		}
		s.Errors.Record(errlog.Entry{Source: errlog.Job, Where: where, Message: g.Error,
			Detail: fmt.Sprintf("%s, guest %d", detail, g.VMID), User: run.User})
		recorded = true
	}
	if !recorded {
		msg := "the run failed"
		for i := len(run.Log) - 1; i >= 0 && i >= len(run.Log)-20; i-- {
			if l := strings.ToLower(run.Log[i]); strings.Contains(l, "error") || strings.Contains(l, "failed") {
				msg = run.Log[i]
				break
			}
		}
		s.Errors.Record(errlog.Entry{Source: errlog.Job, Where: where, Message: msg, Detail: detail, User: run.User})
	}
}

// recordJob records a failed scheduled task (cleanup, update check, a
// target that can't be reached…).
func (s *Server) recordJob(where string, err error) {
	if err == nil || s.Errors == nil {
		return
	}
	s.Errors.Record(errlog.Entry{Source: errlog.Job, Where: where, Message: err.Error()})
}

// ---- API ----

func (s *Server) listErrors(w http.ResponseWriter, r *http.Request, _ *session) {
	q := r.URL.Query()
	if q.Get("count") == "1" { // the sidebar's badge
		open, reopened := s.Errors.Counts()
		writeJSON(w, http.StatusOK, map[string]int{"open": open, "reopened": reopened})
		return
	}
	list := s.Errors.List(errlog.Filter{Status: q.Get("status"), Source: q.Get("source"), Query: q.Get("q")}, 500)
	for i := range list {
		list[i].Stack, list[i].Samples = "", nil // the list stays small; details have them
	}
	open, reopened := s.Errors.Counts()
	writeJSON(w, http.StatusOK, map[string]any{"groups": list, "open": open, "reopened": reopened})
}

func (s *Server) getError(w http.ResponseWriter, r *http.Request, _ *session) {
	g, ok := s.Errors.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such error (it may have been deleted)"))
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// resolveErrors: POST /api/errors/resolve {ids, resolved} (resolved false reopens).
func (s *Server) resolveErrors(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		IDs      []string `json:"ids"`
		Resolved *bool    `json:"resolved"`
	}
	if err := decode(r, &in); err != nil || len(in.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("ids required"))
		return
	}
	resolved := in.Resolved == nil || *in.Resolved
	n := s.Errors.Resolve(in.IDs, resolved, ss.User)
	action := "error.resolve"
	if !resolved {
		action = "error.reopen"
	}
	s.audit(r, ss.User, action, plural(n, "error"), errorNames(s, in.IDs), nil)
	writeJSON(w, http.StatusOK, map[string]int{"changed": n})
}

func (s *Server) deleteErrors(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if err := decode(r, &in); err != nil || len(in.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("ids required"))
		return
	}
	names := errorNames(s, in.IDs)
	n := s.Errors.Delete(in.IDs)
	s.audit(r, ss.User, "error.delete", plural(n, "error"), names, nil)
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}

func errorNames(s *Server, ids []string) string {
	var out []string
	for i, id := range ids {
		if i == 3 {
			out = append(out, fmt.Sprintf("and %d more", len(ids)-3))
			break
		}
		if g, ok := s.Errors.Get(id); ok {
			out = append(out, fmt.Sprintf("%q", clipText(g.Message, 80)))
		}
	}
	return strings.Join(out, ", ")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// clientError: POST /api/errors/client, an error the web app caught.
// Limited per session so a page stuck in a loop can't flood the log.
func (s *Server) clientError(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
		Page    string `json:"page"`
		Agent   string `json:"userAgent"`
	}
	if err := decode(r, &in); err != nil || strings.TrimSpace(in.Message) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("message required"))
		return
	}
	if !s.on("browser_errors") {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": "web app error reports are switched off"})
		return
	}
	if !s.clientLimit.allow(ss.User, time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many error reports"})
		return
	}
	page := clipText(in.Page, 200)
	if i := strings.IndexAny(page, "?"); i >= 0 {
		page = page[:i] // no query strings (could hold tokens)
	}
	id := s.Errors.Record(errlog.Entry{Source: errlog.Browser, Where: page, Message: in.Message, Stack: in.Stack,
		Detail: clipText(strings.TrimSpace(page+" · "+in.Agent), 400), User: ss.User})
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// clientLimiter allows each user a burst of browser reports per minute.
type clientLimiter struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

func newClientLimiter() *clientLimiter { return &clientLimiter{seen: map[string][]time.Time{}} }

func (c *clientLimiter) allow(user string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	var recent []time.Time
	for _, t := range c.seen[user] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	ok := len(recent) < 20
	if ok {
		recent = append(recent, now)
	}
	c.seen[user] = recent
	return ok
}
