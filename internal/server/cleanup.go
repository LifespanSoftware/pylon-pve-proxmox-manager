package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
)

type cleanupView struct {
	Settings config.Cleanup  `json:"settings"`
	Last     *cleanup.Report `json:"last,omitempty"`
	NextAuto *time.Time      `json:"nextAuto,omitempty"`
	Node     string          `json:"node"`
	// HasAPIToken: scheduled runs need the token to delete local backups.
	HasAPIToken bool `json:"hasApiToken"`
	Available   bool `json:"available"`
}

// getCleanup serves GET /api/cleanup: the rules, the last run and the next
// automatic one.
func (s *Server) getCleanup(w http.ResponseWriter, r *http.Request, _ *session) {
	c := s.Cfg.Get()
	v := cleanupView{Settings: c.Cleanup, Node: c.PVE.Node, HasAPIToken: c.PVE.APIToken != "", Available: s.Cleaner != nil}
	if s.Cleaner != nil {
		v.Last = s.Cleaner.Last()
		if c.Cleanup.Auto {
			t := cleanup.NextAuto(time.Now())
			v.NextAuto = &t
		}
	}
	writeJSON(w, http.StatusOK, v)
}

// putCleanup saves the rules and whether they run every day.
func (s *Server) putCleanup(w http.ResponseWriter, r *http.Request, ss *session) {
	var in config.Cleanup
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := cleanup.Validate(in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	err := s.Cfg.Update(func(c *config.Config) error { c.Cleanup = in; return nil })
	detail := "automatic cleanup off"
	if in.Auto {
		detail = "automatic cleanup on (daily)"
	}
	s.audit(r, ss.User, "cleanup.settings", "", detail, err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getCleanup(w, r, ss)
}

// cleanupRun serves POST /api/cleanup/preview and /api/cleanup/run with the
// rules from the form (which needn't be saved yet).
func (s *Server) cleanupRun(dryRun bool) func(http.ResponseWriter, *http.Request, *session) {
	return func(w http.ResponseWriter, r *http.Request, ss *session) {
		if s.Cleaner == nil {
			writeErr(w, http.StatusNotImplemented, errors.New("cleanup isn't available in this Pylon"))
			return
		}
		var in config.Cleanup
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		s.mu.Lock()
		auth := ss.Auth
		s.mu.Unlock()
		rep, err := s.Cleaner.Run(r.Context(), in, auth, dryRun, "manual", ss.User)
		if !dryRun {
			detail := ""
			if err == nil {
				detail = rep.Summary()
			}
			s.audit(r, ss.User, "cleanup.run", rep.Node, detail, err)
		}
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, cleanup.ErrBusy) {
				code = http.StatusConflict
			}
			writeErr(w, code, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	}
}

// StartCleanupLoop runs the daily automatic cleanup and records each run in
// the audit log.
func (s *Server) StartCleanupLoop(ctx context.Context) {
	if s.Cleaner == nil {
		return
	}
	go s.Cleaner.Loop(ctx, s.Cfg.Get, func(rep cleanup.Report, err error) {
		e := AuditEntry{Time: time.Now().UTC(), User: "scheduled", Action: "cleanup.run", Object: rep.Node, OK: err == nil && rep.Failed == 0}
		if err != nil {
			e.Error = err.Error()
		} else {
			e.Detail = rep.Summary()
			if rep.Failed > 0 {
				e.Error = fmt.Sprintf("%d item(s) couldn't be deleted", rep.Failed)
			}
		}
		s.Audit.add(e)
	})
}
