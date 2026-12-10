package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/updates"
)

// Scheduled jobs (System → Scheduled jobs): every piece of work Pylon does
// by itself, in one list, with when it last ran and how that went, when it
// runs next, and "Run now". The list is built from where each job already
// keeps its state (run history, cleanup-state.json, update-state.json),
// plus the small housekeeping tasks tracked here.

type jobResult struct {
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	Status   string     `json:"status"` // running | ok | warning | error
	Detail   string     `json:"detail,omitempty"`
	RunID    string     `json:"runId,omitempty"`
}

type scheduledJob struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`     // backup | host | cleanup | update | housekeeping
	Schedule string     `json:"schedule"` // cron, or "" with When for fixed intervals
	When     string     `json:"when"`     // in words
	Enabled  bool       `json:"enabled"`
	Next     *time.Time `json:"next,omitempty"`
	Last     *jobResult `json:"last,omitempty"`
	Link     string     `json:"link,omitempty"`  // where it's set up
	Right    string     `json:"right"`           // the right "Run now" needs
	CanRun   bool       `json:"canRun"`          // whether "Run now" is possible here at all
	Note     string     `json:"note,omitempty"`  // e.g. why it can't run on schedule
	Count    int        `json:"count,omitempty"` // backup jobs: how many guests, if fixed
}

// housekeeping remembers the last run of Pylon's small internal tasks.
type housekeeping struct {
	mu   sync.Mutex
	last map[string]jobResult
}

func (h *housekeeping) record(id string, started time.Time, err error, detail string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last = map[string]jobResult{}
	}
	fin := time.Now()
	r := jobResult{Started: started, Finished: &fin, Status: "ok", Detail: detail}
	if err != nil {
		r.Status, r.Detail = "error", err.Error()
	}
	h.last[id] = r
}

func (h *housekeeping) get(id string) *jobResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r, ok := h.last[id]; ok {
		return &r
	}
	return nil
}

func runResult(r *backup.Run) *jobResult {
	if r == nil {
		return nil
	}
	out := &jobResult{Started: r.Started, Finished: r.Finished, Status: r.Status, RunID: r.ID}
	ok, failed := 0, 0
	for _, g := range r.Guests {
		switch g.Status {
		case "ok":
			ok++
		case "error":
			failed++
		}
	}
	switch {
	case failed > 0:
		out.Detail = fmt.Sprintf("%d ok, %d failed", ok, failed)
		if m := strings.TrimPrefix(firstGuestError(r), ": "); m != "" {
			out.Detail += ": " + clipText(m, 160)
		}
	case len(r.Guests) > 0 && r.Status != "running":
		out.Detail = fmt.Sprintf("%d of %d done", ok, len(r.Guests))
	}
	return out
}

// updateResult turns pylon-update's last run into a result.
func updateResult(st *updates.State) *jobResult {
	if st == nil {
		return nil
	}
	t := st.Time
	r := &jobResult{Started: t, Finished: &t, Status: "ok", Detail: st.Message}
	switch st.Result {
	case "error":
		r.Status = "error"
	case "rolled-back":
		r.Status = "warning"
	}
	return r
}

const (
	schedHostConfig = "hostconfig"
	schedCleanup    = "cleanup"
	schedUpdate     = "update"
	schedSessions   = "sessions"
	schedTargets    = "targets"
	schedAlerts     = "alerts"
	schedChecklist  = "checklist"
)

func (s *Server) scheduledJobs(ctx context.Context) []scheduledJob {
	cfg := s.Cfg.Get()
	runs := []*backup.Run{}
	if s.Run != nil {
		runs = s.Run.Runs()
	}
	noToken := cfg.PVE.APIToken == ""
	tokenNote := "Scheduled runs need an API token (Settings), so this won't start by itself."
	var out []scheduledJob

	for _, j := range cfg.Jobs {
		sj := scheduledJob{ID: "job:" + j.ID, Name: j.Name, Kind: "backup", Schedule: j.Schedule, When: describeCron(j.Schedule),
			Enabled: j.Enabled, Link: "backups/jobs", Right: "backup", CanRun: true}
		if s.Sched != nil && j.Enabled {
			sj.Next = s.Sched.Next(j.ID)
		}
		for _, r := range runs {
			if r.JobID == j.ID && r.Kind == "backup" {
				sj.Last = runResult(r)
				break
			}
		}
		if !j.All {
			sj.Count = len(j.VMIDs)
		}
		if j.Enabled && noToken {
			sj.Note = tokenNote
		}
		out = append(out, sj)
	}

	hb := cfg.HostBackup
	host := scheduledJob{ID: schedHostConfig, Name: "Host config backup", Kind: "host", Schedule: hb.Schedule, When: describeCron(hb.Schedule),
		Enabled: hb.Enabled, Link: "hostconfig", Right: "backup", CanRun: hb.TargetID != ""}
	if s.Sched != nil && hb.Enabled {
		host.Next = s.Sched.Next(backup.HostBackupID)
	}
	for _, r := range runs {
		if r.Kind == "host" {
			host.Last = runResult(r)
			break
		}
	}
	if !host.CanRun {
		host.Note = "Choose a target for host config copies first."
	} else if hb.Enabled && noToken {
		host.Note = tokenNote
	}
	out = append(out, host)

	if s.Cleaner != nil {
		cl := scheduledJob{ID: schedCleanup, Name: "Host cleanup", Kind: "cleanup", When: "Daily at " + cleanup.NextAuto(time.Now()).Format("15:04") + ", on every node",
			Enabled: cfg.Cleanup.Auto, Link: "cleanup", Right: "configure", CanRun: true}
		if cl.Enabled {
			n := cleanup.NextAuto(time.Now())
			cl.Next = &n
		}
		var newest *cleanup.Report
		failed := 0
		for _, n := range s.cleanupNodes() {
			if r := s.lastCleanup(n.Node); r != nil {
				if newest == nil || r.Time.After(newest.Time) {
					newest = r
				}
				failed += r.Failed
			}
		}
		if newest != nil {
			fin := newest.Time.Add(time.Duration(newest.Duration * float64(time.Second)))
			cl.Last = &jobResult{Started: newest.Time, Finished: &fin, Status: "ok", Detail: newest.Node + ": " + newest.Summary()}
			if failed > 0 {
				cl.Last.Status = "warning"
			}
		}
		out = append(out, cl)
	}

	up := scheduledJob{ID: schedUpdate, Name: "Pylon updates", Kind: "update", When: (updates.When{Time: updates.DefaultTime}).Describe(), Link: "updates", Right: "configure"}
	if s.Systemd != nil && s.Systemd.Managed(ctx) {
		up.CanRun = true
		up.When = s.Systemd.When().Describe()
		if h := updates.Hold(s.DataDir); h != "" {
			up.Note = "Paused after going back to " + h + ": resume them on the Updates page."
		}
		up.Enabled = s.Systemd.TimerEnabled(ctx)
		if up.Enabled {
			up.Next = s.Systemd.NextRun(ctx)
		}
		if s.Systemd.Running(ctx) {
			up.Last = &jobResult{Started: time.Now(), Status: "running", Detail: "installing an update"}
		}
	} else {
		up.Note = "Pylon wasn't installed with install.sh here, so it has no updater."
	}
	if up.Last == nil {
		up.Last = updateResult(updates.ReadState(s.DataDir))
	}
	out = append(out, up)

	if len(cfg.Targets) > 0 {
		tc := scheduledJob{ID: schedTargets, Name: "Target checks", Kind: "housekeeping", When: "Every 10 minutes",
			Enabled: true, Link: "backups/targets", Right: "configure", CanRun: true, Last: s.chores.get(schedTargets)}
		out = append(out, tc)
	}
	al := scheduledJob{ID: schedAlerts, Name: "Alert check", Kind: "housekeeping", When: "Every 10 minutes",
		Enabled: true, Link: "settings", Right: "configure", CanRun: true, Last: s.chores.get(schedAlerts),
		Note: "Looks for full storage, offline nodes and agents, overdue jobs and failed checks, and alerts on new ones."}
	if al.Last != nil {
		n := al.Last.Started.Add(alertSweep)
		al.Next = &n
	}
	out = append(out, al)
	n := 0
	if s.checks != nil {
		s.checks.mu.Lock()
		n = len(s.checks.Checks)
		s.checks.mu.Unlock()
	}
	next := nextChecklistRun(time.Now())
	ck := scheduledJob{ID: schedChecklist, Name: "Daily checklist", Kind: "housekeeping", When: "Daily at 07:00",
		Enabled: true, Next: &next, Link: "checklist", Right: "configure", CanRun: true, Last: s.chores.get(schedChecklist),
		Note: plural(n, "automatic check") + " on the Try it lines from the changelog."}
	out = append(out, ck)
	ses := scheduledJob{ID: schedSessions, Name: "Sign-out of idle sessions", Kind: "housekeeping", When: "Every 5 minutes",
		Enabled: true, Right: "configure", CanRun: true, Last: s.chores.get(schedSessions)}
	if ses.Last != nil {
		n := ses.Last.Started.Add(5 * time.Minute)
		ses.Next = &n
	}
	out = append(out, ses)
	return out
}

// describeCron is a short reading of a cron schedule for the list.
func describeCron(spec string) string {
	if spec == "" {
		return "No schedule"
	}
	f := strings.Fields(spec)
	if len(f) != 5 {
		return spec
	}
	at := ""
	if isNum(f[0]) && isNum(f[1]) {
		h, _ := strconv.Atoi(f[1])
		m, _ := strconv.Atoi(f[0])
		at = fmt.Sprintf(" at %02d:%02d", h, m)
	}
	days := map[string]string{"1-5": "weekdays", "0,6": "weekends", "6,0": "weekends"}
	switch {
	case f[2] == "*" && f[3] == "*" && f[4] == "*" && at != "":
		return "Daily" + at
	case f[2] == "*" && f[3] == "*" && days[f[4]] != "" && at != "":
		return "On " + days[f[4]] + at
	case f[0] == "0" && f[1] == "*" && f[2] == "*" && f[3] == "*" && f[4] == "*":
		return "Hourly"
	case isNum(f[0]) && strings.HasPrefix(f[1], "*/") && f[2] == "*" && f[3] == "*" && f[4] == "*":
		return "Every " + strings.TrimPrefix(f[1], "*/") + " hours"
	case isNum(f[2]) && f[3] == "*" && f[4] == "*" && at != "":
		return "Monthly on day " + f[2] + at
	}
	return spec
}

func isNum(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (s *Server) listScheduled(w http.ResponseWriter, r *http.Request, ss *session) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list := s.scheduledJobs(ctx)
	s.mu.Lock()
	rights := ss.Rights
	s.mu.Unlock()
	type view struct {
		scheduledJob
		Allowed bool `json:"allowed"` // this person may press Run now
	}
	out := make([]view, 0, len(list))
	for _, j := range list {
		out = append(out, view{j, j.CanRun && rights.Has(j.Right)})
	}
	sort.SliceStable(out, func(i, j int) bool { // problems first, then by next run
		rank := func(v view) int {
			if v.Last != nil && v.Last.Status == "error" {
				return 0
			}
			if v.Last != nil && v.Last.Status == "warning" {
				return 1
			}
			return 2
		}
		return rank(out[i]) < rank(out[j])
	})
	writeJSON(w, http.StatusOK, out)
}

// runScheduled: POST /api/scheduled/{id}/run, the "Run now" button.
func (s *Server) runScheduled(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PathValue("id")
	var job *scheduledJob
	for _, j := range s.scheduledJobs(r.Context()) {
		if j.ID == id {
			job = &j
			break
		}
	}
	if job == nil {
		writeErr(w, http.StatusNotFound, errors.New("no such scheduled job"))
		return
	}
	s.mu.Lock()
	rights := ss.Rights
	s.mu.Unlock()
	if !rights.Has(job.Right) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("you need the %s right for that", job.Right))
		return
	}
	if !job.CanRun {
		writeErr(w, http.StatusConflict, errors.New(strings.TrimSpace("it can't run here. "+job.Note)))
		return
	}
	runID, detail, err := s.startScheduled(r.Context(), id, s.sessionAuth(ss), ss.User)
	s.audit(r, ss.User, "scheduled.run", job.Name, joinNonEmpty(detail, runRef(runID)), err)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": runID, "detail": detail})
}

// startScheduled starts one scheduled job now, as user with auth.
func (s *Server) startScheduled(ctx context.Context, id string, auth pve.Auth, user string) (runID, detail string, err error) {
	cfg := s.Cfg.Get()
	switch {
	case strings.HasPrefix(id, "job:"):
		j, ok := cfg.Job(strings.TrimPrefix(id, "job:"))
		if !ok {
			return "", "", errors.New("job not found")
		}
		runID, err = s.Run.StartJob(j, auth, "manual", user)
		return runID, "", err
	case id == schedHostConfig:
		runID, err = s.Run.StartHostBackup(nil, auth, "manual", user)
		return runID, "every node", err
	case id == schedCleanup:
		// Runs in the background on every node with the saved rules, like
		// the daily run, but as this person.
		go s.cleanAllNodesAs(context.WithoutCancel(ctx), cfg, auth, "manual", user)
		return "", "started on every node", nil
	case id == schedUpdate:
		if s.Systemd == nil || !s.Systemd.Managed(ctx) {
			return "", "", errors.New("this Pylon has no updater")
		}
		if s.Systemd.Running(ctx) {
			return "", "", errors.New("an update is already running")
		}
		return "", "update started", s.Systemd.Start(ctx, false)
	case id == schedSessions:
		s.reapOnce(time.Now())
		return "", "", nil
	case id == schedTargets:
		n := s.checkTargetsNow(ctx)
		return "", plural(n, "target") + " checked", nil
	case id == schedAlerts:
		started := time.Now()
		s.sweepAlerts(ctx)
		s.chores.record(schedAlerts, started, nil, "")
		return "", "", nil
	case id == schedChecklist:
		started := time.Now()
		res := s.runChecks(ctx, "")
		failed := 0
		for _, r := range res {
			if !r.OK && !r.Pending {
				failed++
			}
		}
		var err error
		if failed > 0 {
			err = fmt.Errorf("%d of %d automatic checks failed", failed, len(res))
		}
		s.chores.record(schedChecklist, started, err, plural(len(res), "automatic check")+" run")
		return "", plural(len(res), "automatic check") + " run", nil
	}
	return "", "", errors.New("no such scheduled job")
}

// checkTargetsNow re-checks every target and returns how many it checked.
func (s *Server) checkTargetsNow(ctx context.Context) int {
	tc := &s.targetHealth
	tc.mu.Lock()
	tc.m = nil
	tc.mu.Unlock()
	targets := s.Cfg.Get().Targets
	for _, t := range targets {
		s.targetReachable(ctx, t.ID)
	}
	return len(targets)
}

// cleanAllNodesAs runs the saved cleanup rules on every node.
func (s *Server) cleanAllNodesAs(ctx context.Context, c config.Config, auth pve.Auth, trigger, user string) {
	var wg sync.WaitGroup
	who := user
	if who == "" {
		who = "scheduled"
	}
	for _, n := range s.cleanupNodes() {
		wg.Add(1)
		go func(node string) {
			defer wg.Done()
			rep, err := s.cleanNode(ctx, node, c.Cleanup, auth, false, trigger, user)
			e := AuditEntry{Time: time.Now().UTC(), User: who, Action: "cleanup.run", Object: node, OK: err == nil && rep.Failed == 0}
			if err != nil {
				e.Error = err.Error()
				s.recordJob("Host cleanup on "+node, err)
			} else {
				s.recordCleanup(rep)
				e.Detail = rep.Summary()
				if rep.Failed > 0 {
					e.Error = fmt.Sprintf("%d item(s) couldn't be deleted", rep.Failed)
					s.recordJob("Host cleanup on "+node, errors.New(e.Error))
				}
			}
			s.Audit.add(e)
		}(n.Node)
	}
	wg.Wait()
}
