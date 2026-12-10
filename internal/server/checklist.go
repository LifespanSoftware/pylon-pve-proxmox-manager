package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/pve"
)

// The daily checklist (System → Checklist): every "### Try it" line in
// CHANGELOG.md is a line to check. A person marks each Pass or Fail.
// Claude records what it found with save_check (beside the person's mark,
// never replacing it), and can save an automatic check for a line, which
// runs each morning and on demand. Automatic checks only read:
//   - state: look at Pylon's own state, e.g. {source: "updates", checks: [{path: "versions.0.version", op: "exists"}]}
//   - http:  GET pages of Pylon's API as a read-only user, e.g. {requests: [{path: "/api/scheduled", contains: ["Daily checklist"]}]}
// covers "all" means the check tests everything the line says, so it passes
// or fails the line by itself; "part" shows its result and by_hand says what
// a person still has to try.

type checkItem struct {
	ID      string `json:"id"` // "Unreleased#3", "0.8.0#1"
	Version string `json:"version"`
	N       int    `json:"n"`
	Text    string `json:"text"`
}

var reVersionHead = regexp.MustCompile(`^## \[([^\]]+)\]`)

// parseTryIt reads the Try it lines of each version, newest first.
func parseTryIt(changelog string) []checkItem {
	var out []checkItem
	version, inTry, n := "", false, 0
	for _, raw := range strings.Split(strings.ReplaceAll(changelog, "\r", ""), "\n") {
		line := strings.TrimRight(raw, " \t")
		if m := reVersionHead.FindStringSubmatch(line); m != nil {
			version, inTry, n = m[1], false, 0
			continue
		}
		if version == "" {
			continue
		}
		if strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "## ") {
			inTry = strings.HasPrefix(strings.ToLower(line), "### try it")
			continue
		}
		if !inTry {
			continue
		}
		switch {
		case strings.HasPrefix(line, "- "), strings.HasPrefix(line, "* "):
			n++
			out = append(out, checkItem{ID: fmt.Sprintf("%s#%d", version, n), Version: version, N: n, Text: strings.TrimSpace(line[2:])})
		case strings.HasPrefix(raw, "  ") && strings.TrimSpace(line) != "" && len(out) > 0 && out[len(out)-1].Version == version:
			out[len(out)-1].Text += " " + strings.TrimSpace(line)
		}
	}
	return out
}

type checkMark struct {
	Mark string    `json:"mark"` // pass | fail
	Note string    `json:"note,omitempty"`
	By   string    `json:"by"`
	Text string    `json:"text"` // the line as it read when marked
	At   time.Time `json:"at"`
}

type checkCondition struct {
	Path  string `json:"path"`
	Op    string `json:"op"` // exists | truthy | falsy | equals | not_equals | contains | gte | lte | within_hours
	Value any    `json:"value,omitempty"`
}

type checkRequest struct {
	Path        string   `json:"path"`
	Status      int      `json:"status,omitempty"` // default 200
	Contains    []string `json:"contains,omitempty"`
	NotContains []string `json:"not_contains,omitempty"`
}

type checkSpec struct {
	Kind     string           `json:"kind"` // state | http
	Source   string           `json:"source,omitempty"`
	Checks   []checkCondition `json:"checks,omitempty"`
	Requests []checkRequest   `json:"requests,omitempty"`
}

type checkRun struct {
	OK bool `json:"ok"`
	// Pending: what it looks at doesn't exist yet (no update has run); the line stays open.
	Pending bool      `json:"pending,omitempty"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	MS      int64     `json:"ms"`
}

type checkDef struct {
	ItemID  string    `json:"itemId"`
	Spec    checkSpec `json:"spec"`
	Covers  string    `json:"covers"` // all | part
	ByHand  string    `json:"byHand,omitempty"`
	SavedBy string    `json:"savedBy"`
	At      time.Time `json:"at"`
	Last    *checkRun `json:"last,omitempty"`
}

type checklist struct {
	mu     sync.Mutex
	path   string
	Marks  map[string]*checkMark `json:"marks"`  // a person's Pass/Fail
	Claude map[string]*checkMark `json:"claude"` // what Claude found (save_check)
	Checks map[string]*checkDef  `json:"checks"` // automatic checks
	LastRun time.Time            `json:"lastRun,omitzero"`
}

func openChecklist(dataDir string) *checklist {
	c := &checklist{Marks: map[string]*checkMark{}, Claude: map[string]*checkMark{}, Checks: map[string]*checkDef{}}
	if dataDir != "" {
		c.path = filepath.Join(dataDir, "checklist.json")
		if b, err := os.ReadFile(c.path); err == nil {
			_ = json.Unmarshal(b, c)
		}
	}
	for _, m := range []*map[string]*checkMark{&c.Marks, &c.Claude} {
		if *m == nil {
			*m = map[string]*checkMark{}
		}
	}
	if c.Checks == nil {
		c.Checks = map[string]*checkDef{}
	}
	return c
}

func (c *checklist) saveLocked() {
	if c.path == "" {
		return
	}
	b, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return
	}
	if os.WriteFile(c.path+".tmp", b, 0o600) == nil {
		_ = os.Rename(c.path+".tmp", c.path)
	}
}

// ---- running checks ----

var checkOps = map[string]bool{"exists": true, "truthy": true, "falsy": true, "equals": true, "not_equals": true, "contains": true, "gte": true, "lte": true, "within_hours": true}

func (s *Server) checkSources() map[string]func(ctx context.Context) any {
	return map[string]func(ctx context.Context) any{
		"version": func(context.Context) any {
			return map[string]any{"version": backup.Version, "node": s.Cfg.Get().PVE.Node, "demo": s.Demo}
		},
		"updates":   func(ctx context.Context) any { return s.updateStatus(ctx, false) },
		"errors": func(context.Context) any {
			open, reopened := s.Errors.Counts()
			return map[string]any{"open": open, "reopened": reopened, "groups": s.Errors.List(errlog.Filter{Status: "all"}, 50)}
		},
		"alerts": func(context.Context) any {
			list, unread := s.alerts.snapshot()
			if len(list) > 50 {
				list = list[:50]
			}
			a := s.Cfg.Get().Alerts
			return map[string]any{"unread": unread, "alerts": list, "email": a.Email, "emailTo": len(a.EmailTo), "push": a.NtfyURL != "", "warnings": a.Warnings}
		},
		"email": func(context.Context) any {
			e := s.Cfg.Get().Email
			return map[string]any{"configured": e.Configured(), "host": e.Host, "security": e.Security, "from": e.From, "hasPassword": e.Password != ""}
		},
		"knowledge_bank": func(context.Context) any {
			c, from := s.kb()
			return map[string]any{"configured": c.Configured(), "from": from, "url": c.URL}
		},
		"features":    func(context.Context) any { return s.featureStates() },
		"maintenance": func(context.Context) any { return s.Cfg.Get().Maintenance },
		"sessions": func(context.Context) any {
			return map[string]any{"count": s.sessionCount(), "sessions": s.sessionsOf("", "")}
		},
		"scheduled": func(ctx context.Context) any { return map[string]any{"jobs": s.scheduledJobs(ctx)} },
		"targets": func(context.Context) any {
			var out []map[string]any
			for _, t := range s.Cfg.Get().Targets {
				out = append(out, map[string]any{"id": t.ID, "name": t.Name, "kind": t.KindOf(), "where": t.Where()})
			}
			return map[string]any{"targets": out, "count": len(out)}
		},
		"runs": func(context.Context) any {
			runs := s.Run.Runs()
			if len(runs) > 30 {
				runs = runs[:30]
			}
			return map[string]any{"runs": runs}
		},
		"connector": func(context.Context) any {
			st := s.connector
			st.mu.Lock()
			defer st.mu.Unlock()
			return map[string]any{"settings": s.Cfg.Get().Connector, "requests": len(st.Requests), "suggestions": len(st.Suggestions)}
		},
		"attention": func(ctx context.Context) any {
			return map[string]any{"items": s.attentionItems(ctx, pve.Auth{APIToken: s.Cfg.Get().PVE.APIToken})}
		},
		"invites": func(context.Context) any { return map[string]any{"invites": s.invites.list()} },
	}
}

// lookup walks a dotted path ("jobs.0.name") through JSON-shaped data.
func lookup(v any, path string) (any, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var cur any
	_ = json.Unmarshal(b, &cur)
	if path == "" {
		return cur, true
	}
	for _, part := range strings.Split(path, ".") {
		switch x := cur.(type) {
		case map[string]any:
			var ok bool
			if cur, ok = x[part]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			cur = x[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

// evalCondition says whether c holds in data, and what it saw.
func evalCondition(data any, c checkCondition) (ok, pending bool, saw string) {
	v, found := lookup(data, c.Path)
	b, _ := json.Marshal(v)
	saw = clipText(string(b), 120)
	if !found {
		saw = "nothing"
	}
	switch c.Op {
	case "exists":
		return found, !found, saw
	case "truthy":
		return truthy(v), !found, saw
	case "falsy":
		return !truthy(v), false, saw
	case "equals", "not_equals":
		want, _ := json.Marshal(c.Value)
		eq := found && string(b) == string(want)
		if c.Op == "equals" {
			return eq, !found, saw
		}
		return !eq, false, saw
	case "contains":
		needle := fmt.Sprint(c.Value)
		if l, ok := v.([]any); ok {
			for _, x := range l {
				if fmt.Sprint(x) == needle {
					return true, false, saw
				}
			}
			return false, false, saw
		}
		return strings.Contains(fmt.Sprint(v), needle), !found, saw
	case "gte", "lte":
		a, ok1 := num(v)
		w, ok2 := num(c.Value)
		if !ok1 || !ok2 {
			return false, !found, saw
		}
		if c.Op == "gte" {
			return a >= w, false, saw
		}
		return a <= w, false, saw
	case "within_hours":
		t, err := time.Parse(time.RFC3339Nano, fmt.Sprint(v))
		h, ok := num(c.Value)
		if err != nil || !ok {
			return false, !found, saw
		}
		return time.Since(t) <= time.Duration(h*float64(time.Hour)), false, saw
	}
	return false, false, "unknown op " + c.Op
}

func validateSpec(sp checkSpec, sources map[string]func(context.Context) any) error {
	switch sp.Kind {
	case "state":
		if _, ok := sources[sp.Source]; !ok {
			var names []string
			for k := range sources {
				names = append(names, k)
			}
			sort.Strings(names)
			return fmt.Errorf("source is one of %s", strings.Join(names, ", "))
		}
		if len(sp.Checks) == 0 || len(sp.Checks) > 20 {
			return errors.New("give 1 to 20 checks")
		}
		for _, c := range sp.Checks {
			if !checkOps[c.Op] {
				return fmt.Errorf("op %q: use exists, truthy, falsy, equals, not_equals, contains, gte, lte or within_hours", c.Op)
			}
		}
	case "http":
		if len(sp.Requests) == 0 || len(sp.Requests) > 10 {
			return errors.New("give 1 to 10 requests")
		}
		for _, q := range sp.Requests {
			if !strings.HasPrefix(q.Path, "/") || strings.HasPrefix(q.Path, "//") {
				return fmt.Errorf("path %q: a path on Pylon, starting with /", q.Path)
			}
			if strings.HasPrefix(q.Path, "/mcp") || strings.HasPrefix(q.Path, "/oauth") || strings.HasPrefix(q.Path, "/agent/") || strings.HasPrefix(q.Path, "/api/updates/backups") || strings.HasPrefix(q.Path, "/api/transfers") || strings.HasPrefix(q.Path, "/api/hostconfig/download") {
				return fmt.Errorf("%s can't be checked", q.Path)
			}
		}
	default:
		return errors.New(`kind is "state" or "http"`)
	}
	return nil
}

// checkUserKey marks a request made by an http check: it runs as a
// read-only user, GET only, and never leaves the process.
type checkUserKey struct{}

func (s *Server) runCheck(ctx context.Context, sp checkSpec) checkRun {
	start := time.Now()
	done := func(ok, pending bool, msg string) checkRun {
		return checkRun{OK: ok, Pending: pending, Message: msg, At: time.Now().UTC(), MS: time.Since(start).Milliseconds()}
	}
	sources := s.checkSources()
	if err := validateSpec(sp, sources); err != nil {
		return done(false, false, err.Error())
	}
	switch sp.Kind {
	case "state":
		data := sources[sp.Source](ctx)
		var notes []string
		for _, c := range sp.Checks {
			ok, pending, saw := evalCondition(data, c)
			if !ok {
				what := fmt.Sprintf("%s.%s %s", sp.Source, c.Path, c.Op)
				if c.Value != nil {
					what += fmt.Sprintf(" %v", c.Value)
				}
				return done(false, pending, what+": found "+saw)
			}
			notes = append(notes, c.Path+" "+c.Op)
		}
		return done(true, false, "all held: "+strings.Join(notes, ", "))
	case "http":
		h := s.Handler()
		for _, q := range sp.Requests {
			req := httptest.NewRequest(http.MethodGet, q.Path, nil).WithContext(context.WithValue(ctx, checkUserKey{}, true))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			want := q.Status
			if want == 0 {
				want = 200
			}
			body := rec.Body.String()
			if rec.Code != want {
				return done(false, false, fmt.Sprintf("GET %s answered %d, not %d: %s", q.Path, rec.Code, want, clipText(strings.TrimSpace(body), 120)))
			}
			for _, c := range q.Contains {
				if !strings.Contains(body, c) {
					return done(false, false, fmt.Sprintf("GET %s doesn't contain %q", q.Path, c))
				}
			}
			for _, c := range q.NotContains {
				if strings.Contains(body, c) {
					return done(false, false, fmt.Sprintf("GET %s contains %q", q.Path, c))
				}
			}
		}
		return done(true, false, fmt.Sprintf("%d request(s) answered as expected", len(sp.Requests)))
	}
	return done(false, false, "unknown kind")
}

// runChecks runs the saved automatic checks (one item, or all), stores
// their results and returns them.
func (s *Server) runChecks(ctx context.Context, itemID string) map[string]checkRun {
	c := s.checks
	c.mu.Lock()
	var defs []checkDef
	for id, d := range c.Checks {
		if itemID == "" || id == itemID {
			defs = append(defs, *d)
		}
	}
	c.mu.Unlock()
	out := map[string]checkRun{}
	for _, d := range defs {
		out[d.ItemID] = s.runCheck(ctx, d.Spec)
	}
	c.mu.Lock()
	for id, r := range out {
		if d := c.Checks[id]; d != nil {
			r := r
			d.Last = &r
		}
	}
	if itemID == "" {
		c.LastRun = time.Now().UTC()
	}
	c.saveLocked()
	c.mu.Unlock()
	return out
}

// ---- the list as people and Claude see it ----

type checklistLine struct {
	checkItem
	Mark   *checkMark `json:"mark,omitempty"`   // the person's
	Claude *checkMark `json:"claude,omitempty"` // Claude's finding
	Check  *checkDef  `json:"check,omitempty"`
	// State is what the line comes to: pass | fail | open. A person's mark
	// wins; then an automatic check that covers the whole line.
	State string `json:"state"`
	// Changed: the line's text changed after it was marked.
	Changed bool `json:"changed,omitempty"`
}

func (s *Server) checklistLines(version string) []checklistLine {
	items := parseTryIt(s.Changelog)
	c := s.checks
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []checklistLine{}
	for _, it := range items {
		if version != "" && it.Version != version {
			continue
		}
		l := checklistLine{checkItem: it, State: "open"}
		if m := c.Marks[it.ID]; m != nil {
			mm := *m
			l.Mark, l.State, l.Changed = &mm, m.Mark, m.Text != it.Text
		}
		if m := c.Claude[it.ID]; m != nil {
			mm := *m
			l.Claude = &mm
		}
		if d := c.Checks[it.ID]; d != nil {
			dd := *d
			l.Check = &dd
			if l.Mark == nil && d.Covers == "all" && d.Last != nil && !d.Last.Pending {
				l.State = map[bool]string{true: "pass", false: "fail"}[d.Last.OK]
			}
		}
		out = append(out, l)
	}
	return out
}

// GET /api/checklist?version=
func (s *Server) getChecklist(w http.ResponseWriter, r *http.Request, _ *session) {
	lines := s.checklistLines(r.URL.Query().Get("version"))
	counts := map[string]int{}
	for _, l := range lines {
		counts[l.State]++
	}
	s.checks.mu.Lock()
	last := s.checks.LastRun
	s.checks.mu.Unlock()
	res := map[string]any{"lines": lines, "counts": counts, "version": backup.Version}
	if !last.IsZero() {
		res["lastRun"] = last
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/checklist/mark {id, mark: pass|fail|"" (clear), note}
func (s *Server) markChecklist(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		ID   string `json:"id"`
		Mark string `json:"mark"`
		Note string `json:"note"`
	}
	if err := decode(r, &in); err != nil || (in.Mark != "pass" && in.Mark != "fail" && in.Mark != "") {
		writeErr(w, http.StatusBadRequest, errors.New("mark is pass, fail or empty to clear"))
		return
	}
	var item *checkItem
	for _, it := range parseTryIt(s.Changelog) {
		if it.ID == in.ID {
			item = &it
			break
		}
	}
	if item == nil {
		writeErr(w, http.StatusNotFound, errors.New("no such line in this Pylon's changelog"))
		return
	}
	c := s.checks
	c.mu.Lock()
	if in.Mark == "" {
		delete(c.Marks, in.ID)
	} else {
		c.Marks[in.ID] = &checkMark{Mark: in.Mark, Note: clipText(strings.TrimSpace(in.Note), 1000), By: ss.User, Text: item.Text, At: time.Now().UTC()}
	}
	c.saveLocked()
	c.mu.Unlock()
	s.audit(r, ss.User, "checklist.mark", in.ID, orStr(in.Mark, "cleared"), nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// POST /api/checklist/run {id?}
func (s *Server) runChecklist(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		ID string `json:"id"`
	}
	_ = decode(r, &in)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res := s.runChecks(ctx, in.ID)
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

// StartChecklist runs the automatic checks every morning at 07:00 (node time).
func (s *Server) StartChecklist(ctx context.Context) {
	go func() {
		for {
			next := nextChecklistRun(time.Now())
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(next)):
				started := time.Now()
				cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				res := s.runChecks(cctx, "")
				cancel()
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
				s.chores.record(schedChecklist, started, err, fmt.Sprintf("%d automatic check(s) run", len(res)))
			}
		}
	}()
}

func nextChecklistRun(now time.Time) time.Time {
	n := time.Date(now.Year(), now.Month(), now.Day(), 7, 0, 0, 0, now.Location())
	if !n.After(now) {
		n = n.AddDate(0, 0, 1)
	}
	return n
}

// ---- connector tools ----

func toolChecklist(c mcpCall, a map[string]any) (any, error) {
	lines := c.s.checklistLines(argStr(a, "version"))
	if b, _ := a["open_only"].(bool); b {
		var open []checklistLine
		for _, l := range lines {
			if l.State == "open" {
				open = append(open, l)
			}
		}
		lines = open
	}
	sources := []string{}
	for k := range c.s.checkSources() {
		sources = append(sources, k)
	}
	sort.Strings(sources)
	return map[string]any{"version": backup.Version, "lines": lines, "sources": sources,
		"note": "state is the line's outcome: a person's mark wins, then an automatic check with covers=all. Record what you found with save_check."}, nil
}

func toolSaveCheck(c mcpCall, a map[string]any) (any, error) {
	s := c.s
	id := argStr(a, "item_id")
	var item *checkItem
	for _, it := range parseTryIt(s.Changelog) {
		if it.ID == id {
			item = &it
			break
		}
	}
	if item == nil {
		return nil, errors.New("no such line; see checklist for ids")
	}
	out := map[string]any{"item": item}
	// An automatic check: validated and run at once; saved unless dry_run.
	if raw, ok := a["check"]; ok && raw != nil {
		b, _ := json.Marshal(raw)
		var sp checkSpec
		if err := json.Unmarshal(b, &sp); err != nil {
			return nil, fmt.Errorf("check: %w", err)
		}
		if err := validateSpec(sp, s.checkSources()); err != nil {
			return nil, fmt.Errorf("check: %w", err)
		}
		covers := argStr(a, "covers")
		if covers != "all" {
			covers = "part"
		}
		byHand := argStr(a, "by_hand")
		if covers == "part" && byHand == "" {
			return nil, errors.New(`with covers "part", say in by_hand what a person still has to try`)
		}
		ctx, cancel := context.WithTimeout(c.r.Context(), time.Minute)
		res := s.runCheck(ctx, sp)
		cancel()
		out["result"] = res
		if dry, _ := a["dry_run"].(bool); dry {
			out["saved"] = false
		} else {
			d := &checkDef{ItemID: id, Spec: sp, Covers: covers, ByHand: clipText(byHand, 500), SavedBy: c.actor(), At: time.Now().UTC(), Last: &res}
			s.checks.mu.Lock()
			s.checks.Checks[id] = d
			s.checks.saveLocked()
			s.checks.mu.Unlock()
			out["saved"] = true
			s.audit(c.r, c.actor(), "checklist.check", id, covers, nil)
		}
	}
	// What Claude found by trying the line itself.
	if res := argStr(a, "result"); res != "" {
		if res != "pass" && res != "fail" {
			return nil, errors.New("result is pass or fail")
		}
		m := &checkMark{Mark: res, Note: clipText(argStr(a, "note"), 1000), By: c.actor(), Text: item.Text, At: time.Now().UTC()}
		s.checks.mu.Lock()
		s.checks.Claude[id] = m
		s.checks.saveLocked()
		s.checks.mu.Unlock()
		out["recorded"] = m
		s.audit(c.r, c.actor(), "checklist.claude", id, res, nil)
	}
	if len(out) == 1 {
		return nil, errors.New("give a result (pass or fail, with a note) and/or a check to save")
	}
	return out, nil
}

func toolRunChecks(c mcpCall, a map[string]any) (any, error) {
	ctx, cancel := context.WithTimeout(c.r.Context(), 2*time.Minute)
	defer cancel()
	return map[string]any{"results": c.s.runChecks(ctx, argStr(a, "item_id"))}, nil
}

