package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
	"github.com/pylon-ve/pylon/internal/updates"
)

// Change requests and suggestions from the connector, and the admin side of
// it (System → Claude connector).

type changeRequest struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"` // run_job | job_enabled | check_backups | host_config_backup | resolve_error | maintenance | feature_flag | update | rollback
	Params    map[string]string `json:"params"`
	Summary   string            `json:"summary"` // in words, for the admin
	Reason    string            `json:"reason"`
	Status    string            `json:"status"` // pending | rejected | done | failed
	Created   time.Time         `json:"created"`
	By        string            `json:"by"` // "claude (via admin)"
	Client    string            `json:"client"`
	DecidedBy string            `json:"decidedBy,omitempty"`
	DecidedAt time.Time         `json:"decidedAt,omitzero"`
	Result    string            `json:"result,omitempty"` // a run id, or what failed
}

type suggestion struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Detail  string    `json:"detail"`
	Status  string    `json:"status"` // open | added | dismissed
	Created time.Time `json:"created"`
	By      string    `json:"by"`
	Note    string    `json:"note,omitempty"`
	Updated time.Time `json:"updated,omitzero"`
}

const (
	maxPending  = 20
	keepHistory = 200
)

// describe checks a request against the config and says it in words.
func (s *Server) describe(kind string, p map[string]string) (string, error) {
	cfg := s.Cfg.Get()
	switch kind {
	case "run_job", "job_enabled":
		j, ok := cfg.Job(p["job_id"])
		if !ok {
			return "", fmt.Errorf("no job %q; see scheduled_jobs for ids", p["job_id"])
		}
		if kind == "run_job" {
			return fmt.Sprintf("Run backup job %q now", j.Name), nil
		}
		if p["enabled"] == "true" {
			return fmt.Sprintf("Turn on backup job %q", j.Name), nil
		}
		return fmt.Sprintf("Turn off backup job %q", j.Name), nil
	case "check_backups":
		t, ok := cfg.Target(p["target_id"])
		if !ok {
			return "", fmt.Errorf("no target %q; see list_targets for ids", p["target_id"])
		}
		return fmt.Sprintf("Check the latest backup of each guest in %q", t.Name), nil
	case "host_config_backup":
		if !cfg.HostBackup.Enabled {
			return "", errors.New("host config backup isn't set up in Pylon (Protection → Host config)")
		}
		return "Take a host config copy of every node now", nil
	case "resolve_error":
		g, ok := s.Errors.Get(p["error_id"])
		if !ok {
			return "", fmt.Errorf("no error %q; see recent_errors for ids (error:…)", p["error_id"])
		}
		if g.Resolved {
			return "", errors.New("that error is already resolved")
		}
		return fmt.Sprintf("Mark the error %q (%d×) as resolved", clipText(g.Message, 100), g.Count), nil
	case "maintenance":
		if len(p["message"]) > 500 {
			return "", errors.New("keep the message under 500 characters")
		}
		on := cfg.Maintenance.Enabled
		if p["enabled"] != "true" {
			delete(p, "message")
			if !on {
				return "", errors.New("maintenance mode is already off")
			}
			return "Turn maintenance mode off", nil
		}
		if on && (p["message"] == "" || p["message"] == cfg.Maintenance.Message) {
			return "", errors.New("maintenance mode is already on")
		}
		return fmt.Sprintf("Turn maintenance mode on (only admins get in; everyone else sees %q)", maintenanceMessage(config.Maintenance{Message: p["message"]})), nil
	case "feature_flag":
		f, ok := featureByID(p["feature"])
		if !ok {
			ids := []string{}
			for _, x := range Features {
				ids = append(ids, x.ID)
			}
			return "", fmt.Errorf("no feature %q; features are %s", p["feature"], strings.Join(ids, ", "))
		}
		on := p["enabled"] == "true"
		if s.on(f.ID) == on {
			return "", fmt.Errorf("%s is already %s", f.Label, onOff(on))
		}
		return fmt.Sprintf("Turn the feature %q %s", f.Label, onOff(on)), nil
	case "update":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if s.Systemd == nil || !s.Systemd.Managed(ctx) {
			return "", errors.New("this Pylon wasn't installed with install.sh, so it has no updater")
		}
		if s.Updates == nil {
			return "", errors.New("this Pylon doesn't check for releases")
		}
		latest, _, err := s.Updates.Latest(ctx, false)
		if err != nil || latest == nil {
			return "", fmt.Errorf("can't tell what the latest release is: %v", err)
		}
		if !updates.Newer(backup.Version, latest.Tag) && p["force"] != "true" {
			return "", fmt.Errorf("Pylon %s is already the latest release", backup.Version)
		}
		p["version"] = latest.Tag
		return fmt.Sprintf("Update Pylon from %s to %s", backup.Version, latest.Tag), nil
	case "rollback":
		v := p["version"]
		for _, k := range s.keptVersions() {
			if k.Version.Version == v {
				if !k.CanGoBack {
					return "", errors.New(k.Why)
				}
				return fmt.Sprintf("Go back from Pylon %s to %s (automatic updates pause until resumed)", backup.Version, v), nil
			}
		}
		return "", fmt.Errorf("%s isn't kept on this node; see app_status → updates.versions", v)
	}
	return "", fmt.Errorf("unknown request %q", kind)
}

func requestTool(kind string) func(c mcpCall, a map[string]any) (any, error) {
	return func(c mcpCall, a map[string]any) (any, error) {
		s := c.s
		p := map[string]string{}
		for _, k := range []string{"job_id", "target_id", "error_id", "version", "feature", "message"} {
			if v := argStr(a, k); v != "" {
				p[k] = strings.TrimPrefix(v, "error:")
			}
		}
		if e, ok := a["enabled"].(bool); ok {
			p["enabled"] = fmt.Sprint(e)
		} else if kind == "job_enabled" || kind == "maintenance" || kind == "feature_flag" {
			return nil, errors.New("enabled (true or false) is required")
		}
		reason := argStr(a, "reason")
		if reason == "" {
			return nil, errors.New("give a reason: the admin sees it when deciding")
		}
		if len(reason) > 1000 {
			reason = reason[:1000]
		}
		summary, err := s.describe(kind, p)
		if err != nil {
			return nil, err
		}
		req := &changeRequest{ID: config.NewID(6), Kind: kind, Params: p, Summary: summary, Reason: reason, Status: "pending",
			Created: time.Now().UTC(), By: c.actor(), Client: c.g.ClientName}
		st := s.connector
		st.mu.Lock()
		pending := 0
		for _, x := range st.Requests {
			if x.Status != "pending" {
				continue
			}
			pending++
			if x.Kind == kind && fmt.Sprint(x.Params) == fmt.Sprint(p) {
				st.mu.Unlock()
				return map[string]any{"request": x, "note": "the same request is already waiting for an admin"}, nil
			}
		}
		if pending >= maxPending {
			st.mu.Unlock()
			return nil, fmt.Errorf("%d requests are already waiting for an admin; wait until they're decided", pending)
		}
		st.mu.Unlock()

		// A backup run may start at once when the admin allowed it.
		if kind == "run_job" && s.Cfg.Get().Connector.RunJobsNow {
			s.applyRequest(c.r, req, pve.Auth{APIToken: s.Cfg.Get().PVE.APIToken}, "allowed in advance")
			s.storeRequest(req)
			return map[string]any{"request": req, "note": "backup runs are allowed to start at once; see list_runs"}, nil
		}
		s.storeRequest(req)
		s.audit(c.r, c.actor(), "connector.request", req.Summary, "reason: "+req.Reason, nil)
		return map[string]any{"request": req, "note": "nothing changes until an admin approves it in Pylon (System → Claude connector); check list_change_requests"}, nil
	}
}

func (s *Server) storeRequest(req *changeRequest) {
	st := s.connector
	st.mu.Lock()
	defer st.mu.Unlock()
	st.Requests = append([]*changeRequest{req}, st.Requests...)
	if len(st.Requests) > keepHistory {
		st.Requests = st.Requests[:keepHistory]
	}
	st.saveLocked()
}

// applyRequest carries out an approved request with auth, recording the
// outcome on req and in the audit log.
func (s *Server) applyRequest(r *http.Request, req *changeRequest, auth pve.Auth, decidedBy string) {
	cfg := s.Cfg.Get()
	var runID string
	var err error
	who := req.By + ", approved by " + decidedBy
	switch req.Kind {
	case "run_job":
		j, ok := cfg.Job(req.Params["job_id"])
		if !ok {
			err = errors.New("the job no longer exists")
		} else {
			runID, err = s.Run.StartJob(j, auth, "claude", who)
		}
	case "job_enabled":
		on := req.Params["enabled"] == "true"
		err = s.Cfg.Update(func(c *config.Config) error {
			for i := range c.Jobs {
				if c.Jobs[i].ID == req.Params["job_id"] {
					c.Jobs[i].Enabled = on
					return nil
				}
			}
			return errors.New("the job no longer exists")
		})
		if err == nil && s.Sched != nil {
			s.Sched.Reload()
		}
	case "check_backups":
		var st *s3store.Store
		if st, err = s.store(req.Params["target_id"]); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			var list []s3store.Backup
			list, err = st.List(ctx, "")
			cancel()
			if err == nil {
				seen := map[string]bool{}
				var keys []string
				for _, b := range list { // newest first: the first of each guest
					g := fmt.Sprintf("%s/%d", b.Type, b.VMID)
					if !seen[g] {
						seen[g] = true
						keys = append(keys, b.Key)
					}
				}
				if len(keys) == 0 {
					err = errors.New("the target has no backups")
				} else {
					runID, err = s.Run.StartVerify(req.Params["target_id"], keys, backup.VerifyKey{}, "claude", who)
				}
			}
		}
	case "host_config_backup":
		runID, err = s.Run.StartHostBackup(nil, auth, "claude", who)
	case "resolve_error":
		if s.Errors.Resolve([]string{req.Params["error_id"]}, true, who) == 0 {
			err = errors.New("the error was already resolved or deleted")
		}
	case "maintenance":
		_, err = s.setMaintenance(config.Maintenance{Enabled: req.Params["enabled"] == "true", Message: req.Params["message"]}, who)
	case "feature_flag":
		if _, ok := featureByID(req.Params["feature"]); !ok {
			err = errors.New("that feature no longer exists")
		} else {
			err = s.setFeatures(map[string]bool{req.Params["feature"]: req.Params["enabled"] == "true"})
		}
	case "update":
		ctx := context.Background()
		switch {
		case s.Systemd == nil || !s.Systemd.Managed(ctx):
			err = errors.New("this Pylon has no updater")
		case s.Systemd.Running(ctx):
			err = errors.New("an update is already running")
		default:
			err = s.Systemd.Start(ctx, false)
		}
	case "rollback":
		err = s.goBack(context.Background(), req.Params["version"])
	default:
		err = fmt.Errorf("unknown request %q", req.Kind)
	}
	req.DecidedBy, req.DecidedAt = decidedBy, time.Now().UTC()
	if err != nil {
		req.Status, req.Result = "failed", err.Error()
	} else {
		req.Status, req.Result = "done", runRef(runID)
	}
	s.audit(r, req.By, "connector.apply", req.Summary, joinNonEmpty("reason: "+req.Reason, "approved by "+decidedBy, runRef(runID)), err)
}

func toolListRequests(c mcpCall, a map[string]any) (any, error) {
	status := argStr(a, "status")
	st := c.s.connector
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []changeRequest{}
	for _, r := range st.Requests {
		if status == "" || r.Status == status {
			out = append(out, *r)
		}
	}
	return map[string]any{"requests": out}, nil
}

func toolListSuggestions(c mcpCall, a map[string]any) (any, error) {
	status := argStr(a, "status")
	st := c.s.connector
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []suggestion{}
	for _, x := range st.Suggestions {
		if status == "" || x.Status == status {
			out = append(out, *x)
		}
	}
	return map[string]any{"suggestions": out}, nil
}

func toolSuggest(c mcpCall, a map[string]any) (any, error) {
	title, detail := argStr(a, "title"), argStr(a, "detail")
	if title == "" || detail == "" {
		return nil, errors.New("title and detail are required")
	}
	if len(title) > 200 {
		title = title[:200]
	}
	if len(detail) > 4000 {
		detail = detail[:4000]
	}
	x := &suggestion{ID: config.NewID(6), Title: title, Detail: detail, Status: "open", Created: time.Now().UTC(), By: c.actor()}
	st := c.s.connector
	st.mu.Lock()
	open := 0
	for _, y := range st.Suggestions {
		if y.Status == "open" {
			open++
		}
	}
	if open >= 100 {
		st.mu.Unlock()
		return nil, errors.New("100 suggestions are already open; the owner needs to go through them first")
	}
	st.Suggestions = append([]*suggestion{x}, st.Suggestions...)
	st.saveLocked()
	st.mu.Unlock()
	c.s.audit(c.r, c.actor(), "connector.suggest", title, "", nil)
	return map[string]any{"suggestion": x}, nil
}

func toolMarkAdded(c mcpCall, a map[string]any) (any, error) {
	id, note := argStr(a, "id"), argStr(a, "note")
	st := c.s.connector
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, x := range st.Suggestions {
		if x.ID == id {
			x.Status, x.Note, x.Updated = "added", note, time.Now().UTC()
			st.saveLocked()
			return map[string]any{"suggestion": *x}, nil
		}
	}
	return nil, errors.New("no such suggestion; see list_suggestions")
}

// ---- admin API ----

func (s *Server) getConnector(w http.ResponseWriter, r *http.Request, _ *session) {
	st := s.connector
	st.mu.Lock()
	reqs := make([]changeRequest, 0, len(st.Requests))
	for _, x := range st.Requests {
		reqs = append(reqs, *x)
	}
	sugg := make([]suggestion, 0, len(st.Suggestions))
	for _, x := range st.Suggestions {
		sugg = append(sugg, *x)
	}
	st.mu.Unlock()
	tools := []map[string]any{}
	for _, t := range s.allTools() {
		tools = append(tools, map[string]any{"name": t.Name, "title": t.Title, "changes": t.changes})
	}
	sort.SliceStable(tools, func(i, j int) bool { return !tools[i]["changes"].(bool) && tools[j]["changes"].(bool) })
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": s.Cfg.Get().Connector, "url": publicBase(r) + "/mcp", "clients": st.grants(),
		"requests": reqs, "suggestions": sugg, "tools": tools, "hasApiToken": s.Cfg.Get().PVE.APIToken != "",
	})
}

func (s *Server) putConnector(w http.ResponseWriter, r *http.Request, ss *session) {
	var in config.Connector
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	before := s.Cfg.Get().Connector
	err := s.Cfg.Update(func(c *config.Config) error { c.Connector = in; return nil })
	s.audit(r, ss.User, "connector.settings", "", changes("connector", onOff(before.Enabled), onOff(in.Enabled),
		"suggest and request changes", onOff(before.AllowRequests), onOff(in.AllowRequests),
		"backup runs start at once", onOff(before.RunJobsNow), onOff(in.RunJobsNow)), err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getConnector(w, r, ss)
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (s *Server) disconnectClient(w http.ResponseWriter, r *http.Request, ss *session) {
	what, ok := s.connector.disconnect(r.PathValue("id"))
	var err error
	if !ok {
		err = errors.New("no such connection")
	}
	s.audit(r, ss.User, "connector.disconnect", what, "", err)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// decideRequest serves POST /api/connector/requests/{id}/{approve|reject}.
// An approved request runs with the approving admin's own Proxmox rights.
func (s *Server) decideRequest(w http.ResponseWriter, r *http.Request, ss *session) {
	st := s.connector
	st.mu.Lock()
	var req *changeRequest
	for _, x := range st.Requests {
		if x.ID == r.PathValue("id") {
			req = x
		}
	}
	if req == nil || req.Status != "pending" {
		st.mu.Unlock()
		writeErr(w, http.StatusConflict, errors.New("that request isn't waiting any more"))
		return
	}
	req.Status = "deciding" // nobody else decides it meanwhile
	st.mu.Unlock()
	approved := r.PathValue("decision") == "approve"
	if approved {
		s.applyRequest(r, req, s.sessionAuth(ss), ss.User)
	} else {
		req.Status, req.DecidedBy, req.DecidedAt = "rejected", ss.User, time.Now().UTC()
		s.audit(r, ss.User, "connector.reject", req.Summary, "asked by "+req.By, nil)
	}
	if s.on("kb_feedback") {
		s.kbFeedback("Claude asked Pylon to: "+req.Summary+". Its reason: "+req.Reason, approved, "pylon-claude-requests", map[bool]string{true: "approved", false: "turned down"}[approved])
	}
	st.mu.Lock()
	st.saveLocked()
	out := *req
	st.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) setSuggestion(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := decode(r, &in); err != nil || (in.Status != "open" && in.Status != "added" && in.Status != "dismissed") {
		writeErr(w, http.StatusBadRequest, errors.New("status is open, added or dismissed"))
		return
	}
	st := s.connector
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, x := range st.Suggestions {
		if x.ID == r.PathValue("id") {
			was := x.Status
			x.Status, x.Updated = in.Status, time.Now().UTC()
			if in.Note != "" {
				x.Note = strings.TrimSpace(in.Note)
			}
			st.saveLocked()
			if was != in.Status && in.Status != "open" && s.on("kb_feedback") {
				s.kbFeedback("Suggested for Pylon: "+x.Title+". "+clipText(x.Detail, 400), in.Status == "added", "pylon-suggestions", x.Note)
			}
			writeJSON(w, http.StatusOK, *x)
			return
		}
	}
	writeErr(w, http.StatusNotFound, errors.New("no such suggestion"))
}
