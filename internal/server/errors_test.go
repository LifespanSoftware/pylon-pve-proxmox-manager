package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/errlog"
)

func TestErrorLogEndpoints(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")

	// A browser error, reported twice, is one group with a count of two.
	for i := 0; i < 2; i++ {
		w := e.do("POST", "/api/errors/client", admin, map[string]string{"message": "Cannot read properties of undefined (reading 'map')",
			"stack": "TypeError: ...\n at Jobs (https://x/assets/index-abcdef12.js:1:2)", "page": "https://x/#/backups?token=secret"})
		if w.Code != 200 {
			t.Fatalf("client error: %d %s", w.Code, w.Body)
		}
	}
	// A panic in a handler is caught, answered with a 500 and recorded.
	e.srv.Errors.Record(errlog.Entry{Source: errlog.Job, Where: "backup: Nightly", Message: "bucket gone"})

	var list struct {
		Groups []errlog.Group `json:"groups"`
		Open   int            `json:"open"`
	}
	w := e.do("GET", "/api/errors", admin, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if list.Open != 2 || len(list.Groups) != 2 {
		t.Fatalf("list: %s", w.Body)
	}
	var browser errlog.Group
	for _, g := range list.Groups {
		if g.Source == errlog.Browser {
			browser = g
		}
	}
	if browser.Count != 2 || strings.Contains(browser.Where, "secret") {
		t.Fatalf("browser group: %+v", browser)
	}

	// Details have the stack; resolve hides it; it reopens when it happens again.
	w = e.do("GET", "/api/errors/"+browser.ID, admin, nil)
	if !strings.Contains(w.Body.String(), "assets/index") {
		t.Fatalf("details: %s", w.Body)
	}
	if w = e.do("POST", "/api/errors/resolve", admin, map[string]any{"ids": []string{browser.ID}}); w.Code != 200 {
		t.Fatalf("resolve: %d %s", w.Code, w.Body)
	}
	w = e.do("GET", "/api/errors", admin, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if list.Open != 1 {
		t.Fatalf("after resolve: %s", w.Body)
	}
	e.do("POST", "/api/errors/client", admin, map[string]string{"message": "Cannot read properties of undefined (reading 'map')",
		"stack": "TypeError: ...\n at Jobs (https://x/assets/index-99999999.js:3:4)", "page": "https://x/#/backups"})
	g, _ := e.srv.Errors.Get(browser.ID)
	if g.Resolved || g.Reopened != 1 || g.Count != 3 {
		t.Fatalf("didn't reopen: %+v", g)
	}

	// Resolving is in the audit log, and needs Sys.Modify.
	if !strings.Contains(e.do("GET", "/api/audit", admin, nil).Body.String(), "error.resolve") {
		t.Fatal("resolve not audited")
	}
	viewer := e.login("viewer@pve")
	if w := e.do("POST", "/api/errors/resolve", viewer, map[string]any{"ids": []string{browser.ID}}); w.Code != http.StatusForbidden {
		t.Fatalf("viewer resolved: %d", w.Code)
	}
}

func TestPanicsAndServerErrorsAreRecorded(t *testing.T) {
	e := newEnv(t)
	h := e.srv.recordErrors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/boom":
			var m map[string]int
			m["x"] = 1 // nil map: panics
		case "/fail":
			writeErr(w, http.StatusInternalServerError, errTest)
		case "/api/pve/nodes":
			writeErr(w, http.StatusInternalServerError, errTest) // Proxmox's, not ours
		}
	}))
	e.handler = h
	if w := e.do("GET", "/boom", "", nil); w.Code != 500 {
		t.Fatalf("panic answered %d", w.Code)
	}
	e.do("GET", "/fail", "", nil)
	e.do("GET", "/api/pve/nodes", "", nil)
	list := e.srv.Errors.List(errlog.Filter{}, 0)
	if len(list) != 2 {
		t.Fatalf("groups: %+v", list)
	}
	var sawPanic bool
	for _, g := range list {
		if strings.HasPrefix(g.Message, "panic:") && strings.Contains(g.Stack, "errors_test.go") {
			sawPanic = true
		}
	}
	if !sawPanic {
		t.Fatalf("panic not recorded with its stack: %+v", list)
	}
}

var errTest = testErr("disk on fire")

type testErr string

func (e testErr) Error() string { return string(e) }

func TestScheduledJobs(t *testing.T) {
	e := newEnv(t)
	admin := e.login("root@pam")
	w := e.do("GET", "/api/scheduled", admin, nil)
	if w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var list []struct {
		ID, Name, Kind string
		Allowed        bool
	}
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	ids := map[string]bool{}
	for _, j := range list {
		ids[j.ID] = true
	}
	for _, want := range []string{schedHostConfig, schedUpdate, schedSessions} {
		if !ids[want] {
			t.Errorf("%s missing from %s", want, w.Body)
		}
	}
	// Run now on a housekeeping job records its result.
	if w := e.do("POST", "/api/scheduled/sessions/run", admin, nil); w.Code != 200 {
		t.Fatalf("run now: %d %s", w.Code, w.Body)
	}
	if r := e.srv.chores.get(schedSessions); r == nil || r.Status != "ok" {
		t.Fatalf("no result: %+v", r)
	}
	// A read-only user sees the list but can't run anything.
	viewer := e.login("viewer@pve")
	if w := e.do("POST", "/api/scheduled/sessions/run", viewer, nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer ran a job: %d", w.Code)
	}
	if describeCron("30 2 * * *") != "Daily at 02:30" || describeCron("0 */6 * * *") != "Every 6 hours" {
		t.Errorf("describeCron: %q %q", describeCron("30 2 * * *"), describeCron("0 */6 * * *"))
	}
}
