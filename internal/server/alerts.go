package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/mail"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/updates"
)

// Alerts: new problems go to the bell in Pylon's top bar, and on by email
// and as a push notification (ntfy) when those are set up (Settings →
// Alerts). Sources: the error log (new or reopened errors), backup runs that
// fail or partly fail, and a sweep every 10 minutes of what needs attention
// (storage nearly full, a node or agent offline, an overdue job, an
// unreachable target, a failed check), plus a new release (bell only).
// The same alert isn't repeated within alertQuiet.

const (
	alertKeep  = 200
	alertQuiet = 24 * time.Hour
	alertSweep = 10 * time.Minute
)

type alert struct {
	ID     string    `json:"id"`
	Key    string    `json:"key"` // what it's about, for not repeating it
	Time   time.Time `json:"time"`
	Level  string    `json:"level"` // err | warn | info
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Link   string    `json:"link,omitempty"` // a route in the web app
	Read   bool      `json:"read"`
	Count  int       `json:"count,omitempty"` // repeats within alertQuiet
	Sent   []string  `json:"sent,omitempty"`  // email, push
	Failed string    `json:"failed,omitempty"`
}

type alertStore struct {
	mu   sync.Mutex
	path string
	list []*alert // newest first
	// send delivers one alert outside Pylon (swapped in tests).
	send func(a alert) (sent []string, err error)
}

func openAlerts(dataDir string) *alertStore {
	st := &alertStore{}
	if dataDir != "" {
		st.path = filepath.Join(dataDir, "alerts.json")
		if b, err := os.ReadFile(st.path); err == nil {
			_ = json.Unmarshal(b, &st.list)
		}
	}
	return st
}

func (st *alertStore) saveLocked() {
	if st.path == "" {
		return
	}
	b, err := json.Marshal(st.list)
	if err != nil {
		return
	}
	if os.WriteFile(st.path+".tmp", b, 0o600) == nil {
		_ = os.Rename(st.path+".tmp", st.path)
	}
}

// add records a, unless the same key alerted within alertQuiet (then it
// counts a repeat). It reports whether a is new, so it's sent on.
func (st *alertStore) add(a alert) (*alert, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if a.Time.IsZero() {
		a.Time = time.Now().UTC()
	}
	for _, x := range st.list {
		if x.Key == a.Key && a.Time.Sub(x.Time) < alertQuiet {
			x.Count++
			st.saveLocked()
			return x, false
		}
	}
	a.ID = config.NewID(6)
	n := &a
	st.list = append([]*alert{n}, st.list...)
	if len(st.list) > alertKeep {
		st.list = st.list[:alertKeep]
	}
	st.saveLocked()
	return n, true
}

func (st *alertStore) snapshot() (out []alert, unread int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out = make([]alert, 0, len(st.list))
	for _, a := range st.list {
		out = append(out, *a)
		if !a.Read {
			unread++
		}
	}
	return out, unread
}

// level filters: errors always go out; warnings when asked for; info
// (a new release) only to the bell.
func goesOut(level string, c config.Alerts) bool {
	return level == "err" || (level == "warn" && c.Warnings)
}

// notify records an alert and sends it on in the background.
func (s *Server) notify(a alert) {
	if s.alerts == nil {
		return
	}
	n, isNew := s.alerts.add(a)
	c := s.Cfg.Get().Alerts
	channels := (c.Email && len(c.EmailTo) > 0) || c.NtfyURL != ""
	if !isNew || !channels || !goesOut(n.Level, c) {
		return
	}
	snap := *n
	go func() {
		send := s.alerts.send
		if send == nil {
			send = s.sendAlert
		}
		sent, err := send(snap)
		s.alerts.mu.Lock()
		n.Sent = sent
		if err != nil {
			n.Failed = err.Error()
		}
		s.alerts.saveLocked()
		s.alerts.mu.Unlock()
		if err != nil {
			s.recordJob("Alerts: sending", err)
		}
	}()
}

// sendAlert sends a by email and push, as set up; it returns where it went.
func (s *Server) sendAlert(a alert) ([]string, error) {
	cfg := s.Cfg.Get()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var sent []string
	var errs []error
	link := s.linkTo(a.Link)
	if cfg.Alerts.Email && len(cfg.Alerts.EmailTo) > 0 {
		body := a.Title + "\n"
		if a.Detail != "" {
			body += "\n" + a.Detail + "\n"
		}
		if link != "" {
			body += "\nOpen Pylon: " + link + "\n"
		}
		body += "\n— Pylon on " + cfg.PVE.Node + ". Change where alerts go in Settings → Alerts.\n"
		err := mail.Send(ctx, cfg.Email, mail.Message{To: cfg.Alerts.EmailTo, Subject: "[Pylon " + cfg.PVE.Node + "] " + a.Title, Body: body})
		if err != nil {
			errs = append(errs, fmt.Errorf("email: %w", err))
		} else {
			sent = append(sent, "email")
		}
	}
	if cfg.Alerts.NtfyURL != "" {
		if err := sendNtfy(ctx, cfg.Alerts, a, cfg.PVE.Node, link); err != nil {
			errs = append(errs, fmt.Errorf("push: %w", err))
		} else {
			sent = append(sent, "push")
		}
	}
	return sent, errors.Join(errs...)
}

func sendNtfy(ctx context.Context, c config.Alerts, a alert, node, link string) error {
	body := a.Detail
	if body == "" {
		body = a.Title
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.NtfyURL, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", headerSafe("Pylon "+node+": "+a.Title))
	prio := map[string]string{"err": "high", "warn": "default", "info": "low"}[a.Level]
	req.Header.Set("Priority", prio)
	req.Header.Set("Tags", map[string]string{"err": "rotating_light", "warn": "warning", "info": "information_source"}[a.Level])
	if link != "" {
		req.Header.Set("Click", link)
	}
	if c.NtfyToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.NtfyToken)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s answered %s %s", c.NtfyURL, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// headerSafe keeps a header value to one line (Go's client refuses
// control characters; ntfy reads UTF-8 titles).
func headerSafe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r == 127 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return clipText(b.String(), 250)
}

// linkTo is a full link to a page of the web app, when Pylon knows its
// address (from the last sign-in).
func (s *Server) linkTo(route string) string {
	s.mu.Lock()
	base := s.baseURL
	s.mu.Unlock()
	if base == "" {
		return ""
	}
	if route == "" {
		return base + "/"
	}
	return base + "/#/" + route
}

// ---- sources ----

// alertError: a new or reopened group in the error log. Failed runs alert
// through alertRun instead, and errors sending alerts don't alert.
func (s *Server) alertError(g errlog.Group, reopened bool) {
	if strings.HasPrefix(g.Where, "Alerts:") || (len(g.Samples) > 0 && strings.HasPrefix(g.Samples[0].Detail, "run:")) {
		return
	}
	level, title := "err", "New error: "+g.Where
	switch {
	case g.Source == errlog.Browser:
		level, title = "warn", "Error in the web app: "+g.Where
	case g.Where == "":
		title = "New error in Pylon"
	}
	if reopened {
		title = "An error came back: " + g.Where
	}
	s.notify(alert{Key: "error:" + g.ID + fmt.Sprint(":", g.Reopened), Level: level, Title: clipText(title, 150), Detail: clipText(g.Message, 500), Link: "errors"})
}

// alertRun: a backup, check, restore or copy failed or partly failed.
func (s *Server) alertRun(run *backup.Run) {
	if run.Status != "error" && run.Status != "warning" {
		return
	}
	what := map[string]string{"backup": "Backup", "restore": "Restore", "verify": "Backup check", "library": "Library transfer", "host": "Host config copy"}[run.Kind]
	if what == "" {
		what = "Run"
	}
	name := run.JobName
	if name != "" {
		name = " “" + name + "”"
	}
	ok, failed := 0, 0
	for _, g := range run.Guests {
		switch g.Status {
		case "ok":
			ok++
		case "error":
			failed++
		}
	}
	level, title := "err", what+name+" failed"
	if run.Status == "warning" {
		level, title = "warn", fmt.Sprintf("%s%s: %d of %d failed", what, name, failed, ok+failed)
	}
	detail := strings.TrimPrefix(firstGuestError(run), ": ")
	link := "backups/history"
	if run.Kind == "host" {
		link = "hostconfig"
	}
	s.notify(alert{Key: "run:" + run.ID, Level: level, Title: title, Detail: clipText(detail, 500), Link: link})
}

// alertKinds are the attention items the sweep alerts on (others come from
// the error log or runs).
var alertKinds = []string{"storage-", "node-", "agent-", "job-overdue-", "check-failed-", "target-", "no-token"}

// sweepAlerts looks at what needs attention and alerts on what's new.
func (s *Server) sweepAlerts(ctx context.Context) {
	cfg := s.Cfg.Get()
	if s.Run == nil {
		return
	}
	for _, it := range s.attentionItems(ctx, pve.Auth{APIToken: cfg.PVE.APIToken}) {
		for _, k := range alertKinds {
			if strings.HasPrefix(it.ID, k) {
				s.notify(alert{Key: "attention:" + it.ID, Level: it.Level, Title: it.Title, Detail: it.Detail, Link: it.Link})
				break
			}
		}
	}
	if s.Updates != nil {
		if latest, _, err := s.Updates.Latest(ctx, false); err == nil && latest != nil && updates.Newer(backup.Version, latest.Tag) {
			s.notify(alert{Key: "release:" + latest.Tag, Level: "info", Title: "Pylon " + latest.Tag + " is available", Detail: "You have " + backup.Version + ". See what's new on the Updates page.", Link: "updates"})
		}
	}
}

// StartAlerts sweeps every alertSweep (first after a minute, so a restart
// doesn't race the nodes coming back).
func (s *Server) StartAlerts(ctx context.Context) {
	go func() {
		t := time.NewTimer(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				started := time.Now()
				sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				s.sweepAlerts(sctx)
				cancel()
				s.chores.record(schedAlerts, started, nil, "")
				t.Reset(alertSweep)
			}
		}
	}()
}

// ---- API ----

// GET /api/alerts: the bell.
func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request, _ *session) {
	list, unread := s.alerts.snapshot()
	if r.URL.Query().Get("count") == "1" {
		writeJSON(w, http.StatusOK, map[string]int{"unread": unread})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": list, "unread": unread})
}

// POST /api/alerts/read {ids} or {all: true}.
func (s *Server) readAlerts(w http.ResponseWriter, r *http.Request, _ *session) {
	var in struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	want := map[string]bool{}
	for _, id := range in.IDs {
		want[id] = true
	}
	st := s.alerts
	st.mu.Lock()
	for _, a := range st.list {
		if in.All || want[a.ID] {
			a.Read = true
		}
	}
	st.saveLocked()
	st.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type alertSettingsView struct {
	config.Alerts
	HasNtfyToken bool `json:"hasNtfyToken"`
	EmailReady   bool `json:"emailReady"`
}

func (s *Server) getAlertSettings(w http.ResponseWriter, r *http.Request, _ *session) {
	cfg := s.Cfg.Get()
	v := alertSettingsView{Alerts: cfg.Alerts, HasNtfyToken: cfg.Alerts.NtfyToken != "", EmailReady: cfg.Email.Configured()}
	v.NtfyToken = ""
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putAlertSettings(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		config.Alerts
		ClearNtfyToken bool `json:"clearNtfyToken"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var to []string
	for _, a := range in.EmailTo {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		if err := mail.CheckAddress(a); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		to = append(to, a)
	}
	in.EmailTo = to
	in.NtfyURL = strings.TrimSpace(in.NtfyURL)
	if in.NtfyURL != "" && !strings.HasPrefix(in.NtfyURL, "https://") && !strings.HasPrefix(in.NtfyURL, "http://") {
		writeErr(w, http.StatusBadRequest, errors.New("the ntfy address is a URL, e.g. https://ntfy.sh/my-pylon-alerts"))
		return
	}
	if in.Email && len(to) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("add at least one address to email alerts to"))
		return
	}
	before := s.Cfg.Get().Alerts
	err := s.Cfg.Update(func(c *config.Config) error {
		tok := c.Alerts.NtfyToken
		c.Alerts = in.Alerts
		switch {
		case in.ClearNtfyToken:
			c.Alerts.NtfyToken = ""
		case in.NtfyToken == "":
			c.Alerts.NtfyToken = tok
		}
		return nil
	})
	s.audit(r, ss.User, "alerts.settings", "", changes("email", onOff(before.Email), onOff(in.Email),
		"email to", strings.Join(before.EmailTo, ", "), strings.Join(in.EmailTo, ", "),
		"push", orStr(before.NtfyURL, "off"), orStr(in.NtfyURL, "off"),
		"warnings", onOff(before.Warnings), onOff(in.Warnings)), err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if in.Email != before.Email || (in.NtfyURL != "") != (before.NtfyURL != "") {
		var ways []string
		if in.Email {
			ways = append(ways, "email")
		}
		if in.NtfyURL != "" {
			ways = append(ways, "push notifications (ntfy)")
		}
		if len(ways) > 0 {
			s.kbRemember("preference", "Pylon's alerts should reach the owner by "+strings.Join(ways, " and ")+".", "alerts")
		}
	}
	s.getAlertSettings(w, r, ss)
}

// POST /api/alerts/test: sends a test alert now and says where it went.
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request, ss *session) {
	cfg := s.Cfg.Get()
	if !(cfg.Alerts.Email && len(cfg.Alerts.EmailTo) > 0) && cfg.Alerts.NtfyURL == "" {
		writeErr(w, http.StatusBadRequest, errors.New("turn on email or push first, and save"))
		return
	}
	a := alert{Level: "info", Title: "Test alert", Detail: "Sent by " + ss.User + " from Settings → Alerts. Alerts about failures arrive like this.", Link: "settings"}
	sent, err := s.sendAlert(a)
	s.audit(r, ss.User, "alerts.test", "", strings.Join(sent, ", "), err)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "sent": sent})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": sent})
}
