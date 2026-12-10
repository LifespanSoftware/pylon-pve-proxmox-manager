package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
	"github.com/pylon-ve/pylon/internal/updates"
)

// The Overview starts with what needs someone to act: failed or overdue
// backups, failed checks, offline nodes and agents, full storage, missing
// settings, a failed update. Each item says what's wrong and links to where
// it's fixed. Nothing here changes anything.

type attentionItem struct {
	ID     string `json:"id"`    // stable, for keys
	Level  string `json:"level"` // err | warn
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Link   string `json:"link,omitempty"` // a route in the web app, e.g. backups/history
}

// targetCheck caches whether a target's bucket answered, so the Overview
// doesn't reach S3 on every refresh.
type targetCheck struct {
	at  time.Time
	err string
}

type targetChecks struct {
	mu sync.Mutex
	m  map[string]targetCheck
}

const targetCheckEvery = 10 * time.Minute

func (s *Server) targetReachable(ctx context.Context, id string) string {
	tc := &s.targetHealth
	tc.mu.Lock()
	if tc.m == nil {
		tc.m = map[string]targetCheck{}
	}
	c, ok := tc.m[id]
	tc.mu.Unlock()
	if ok && time.Since(c.at) < targetCheckEvery {
		return c.err
	}
	t, found := s.Cfg.Get().Target(id)
	msg := ""
	if !found {
		return ""
	}
	started := time.Now()
	if st, err := s3store.NewContext(ctx, t); err != nil {
		msg = err.Error()
	} else {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := st.ListHosts(cctx, "__pylon-reachability__") // one cheap LIST
		cancel()
		if err != nil {
			msg = err.Error()
		}
	}
	tc.mu.Lock()
	if tc.m == nil {
		tc.m = map[string]targetCheck{}
	}
	tc.m[id] = targetCheck{at: time.Now(), err: msg}
	tc.mu.Unlock()
	var err error
	if msg != "" {
		err = fmt.Errorf("%s: %s", t.Name, msg)
		s.recordJob("Target check: "+t.Name, errors.New(msg))
	}
	s.chores.record(schedTargets, started, err, "last checked: "+t.Name)
	return msg
}

// attention serves GET /api/attention.
func (s *Server) attention(w http.ResponseWriter, r *http.Request, ss *session) {
	writeJSON(w, http.StatusOK, s.attentionItems(r.Context(), s.sessionAuth(ss)))
}

// attentionItems lists what needs someone to act; auth reads nodes and
// storage from Proxmox (with its rights).
func (s *Server) attentionItems(ctx context.Context, auth pve.Auth) []attentionItem {
	cfg := s.Cfg.Get()
	runs := s.Run.Runs() // newest first
	now := time.Now()
	out := []attentionItem{}
	add := func(it attentionItem) { out = append(out, it) }

	// Pylon's own faults in the error log (failed backups have their own items below).
	if s.Errors != nil {
		var own []errlog.Group
		for _, src := range []string{errlog.Server, errlog.Browser} {
			own = append(own, s.Errors.List(errlog.Filter{Source: src}, 0)...)
		}
		if len(own) > 0 {
			reopened := 0
			for _, g := range own {
				if g.Reopened > 0 {
					reopened++
				}
			}
			title := fmt.Sprintf("%s in the error log", plural(len(own), "open error"))
			detail := short(own[0].Message)
			if reopened > 0 {
				detail = fmt.Sprintf("%d came back after being resolved. Latest: %s", reopened, detail)
			}
			add(attentionItem{ID: "errors", Level: "warn", Title: title, Detail: detail, Link: "errors"})
		}
	}

	// Backup jobs: the last run failed, or a scheduled run didn't happen.
	scheduled := false
	for _, j := range cfg.Jobs {
		var last, lastOK *backup.Run
		for _, run := range runs {
			if run.Kind != "backup" || run.JobID != j.ID || run.Status == "running" {
				continue
			}
			if last == nil {
				last = run
			}
			if run.Status == "ok" || run.Status == "warning" {
				lastOK = run
				break
			}
		}
		if j.Enabled && j.Schedule != "" {
			scheduled = true
		}
		switch {
		case last != nil && last.Status == "error":
			add(attentionItem{ID: "job-failed-" + j.ID, Level: "err", Title: fmt.Sprintf("Backup job %q failed", j.Name),
				Detail: "Last run " + ago(last.Started) + firstGuestError(last), Link: "backups/history"})
		case last != nil && last.Status == "warning":
			n := 0
			for _, g := range last.Guests {
				if g.Status == "error" {
					n++
				}
			}
			add(attentionItem{ID: "job-partial-" + j.ID, Level: "warn", Title: fmt.Sprintf("Backup job %q: %d guest(s) failed", j.Name, n),
				Detail: "Last run " + ago(last.Started) + firstGuestError(last), Link: "backups/history"})
		}
		if j.Enabled && j.Schedule != "" && lastOK != nil {
			// Overdue: a scheduled time passed more than an hour ago with no
			// successful run since the last good one.
			if next, err := backup.NextRuns(j.Schedule, lastOK.Started, 1); err == nil && len(next) == 1 && now.Sub(next[0]) > time.Hour {
				if !(last != nil && last.Started.After(next[0])) { // a failed run is reported above
					add(attentionItem{ID: "job-overdue-" + j.ID, Level: "warn", Title: fmt.Sprintf("Backup job %q is overdue", j.Name),
						Detail: "It should have run " + ago(next[0]) + "; the last good backup was " + ago(lastOK.Started), Link: "backups"})
				}
			}
		}
	}

	// Things that run without anyone signed in need the API token.
	if cfg.PVE.APIToken == "" && (scheduled || cfg.HostBackup.Enabled || cfg.Cleanup.Auto) {
		add(attentionItem{ID: "no-token", Level: "err", Title: "Scheduled work can't run: no API token",
			Detail: "Scheduled backups, host config copies and cleanups use the API token from Settings.", Link: "settings"})
	}

	// Host config copies and restores that failed last time.
	for _, kind := range []struct{ kind, title, link string }{{"host", "Host config backup failed", "hostconfig"}, {"restore", "A restore failed", "backups/history"}} {
		for _, run := range runs {
			if run.Kind != kind.kind || run.Status == "running" {
				continue
			}
			if run.Status == "error" || (kind.kind == "host" && run.Status == "warning") {
				if kind.kind == "restore" && now.Sub(run.Started) > 3*24*time.Hour {
					break
				}
				add(attentionItem{ID: kind.kind + "-failed", Level: "err", Title: kind.title, Detail: ago(run.Started) + firstGuestError(run), Link: kind.link})
			}
			break
		}
	}

	// Backup checks: the most recent check of each guest failed.
	for _, t := range cfg.Targets {
		latest := map[string]backup.Verification{}
		for key, v := range s.Run.Verified(t.ID) {
			b, ok := s3store.ParseKey(key)
			if !ok {
				continue
			}
			g := fmt.Sprintf("%s/%d", b.Type, b.VMID)
			if cur, ok := latest[g]; !ok || v.Checked.After(cur.Checked) {
				latest[g] = v
			}
		}
		var bad []string
		for g, v := range latest {
			if v.Status == "failed" {
				bad = append(bad, strings.SplitN(g, "/", 2)[1])
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			add(attentionItem{ID: "check-failed-" + t.ID, Level: "err", Title: fmt.Sprintf("Backup check failed for %d guest(s) in %s", len(bad), t.Name),
				Detail: "Guests " + strings.Join(bad, ", "), Link: "backups/snapshots"})
		}
		if msg := s.targetReachable(ctx, t.ID); msg != "" {
			add(attentionItem{ID: "target-" + t.ID, Level: "err", Title: fmt.Sprintf("Backup target %q can't be reached", t.Name), Detail: short(msg), Link: "backups/targets"})
		}
	}

	// Nodes, agents and storage, as this person's Proxmox rights show them.
	if res, err := s.PVE.Resources(ctx, auth, ""); err == nil {
		for _, n := range res {
			switch {
			case n.Type == "node" && n.Status != "online":
				add(attentionItem{ID: "node-" + n.Node, Level: "err", Title: "Node " + n.Node + " is offline", Link: "nodes"})
			case n.Type == "storage" && n.Status == "available" && n.MaxDisk > 0:
				used := float64(n.Disk) / float64(n.MaxDisk)
				if used >= 0.9 {
					lvl := "warn"
					if used >= 0.97 {
						lvl = "err"
					}
					add(attentionItem{ID: "storage-" + n.Node + "-" + n.Storage, Level: lvl, Title: fmt.Sprintf("Storage %s on %s is %.0f%% full", n.Storage, n.Node, used*100),
						Detail: backup.HumanBytes(n.MaxDisk-n.Disk) + " free", Link: "storage"})
				}
			}
		}
	}
	if s.Hub != nil {
		for _, a := range s.Hub.Agents() {
			if !a.Connected(now) {
				seen := "never connected"
				if !a.LastSeen.IsZero() {
					seen = "last seen " + ago(a.LastSeen)
				}
				add(attentionItem{ID: "agent-" + a.Node, Level: "warn", Title: "The Pylon agent on " + a.Node + " is offline",
					Detail: seen + ". Backups of its guests can't run. Check systemctl status pylon on " + a.Node + ".", Link: "nodes"})
			}
		}
	}

	// Pylon's own update.
	if st := updates.ReadState(s.DataDir); st != nil && (st.Result == "rolled-back" || st.Result == "error") && now.Sub(st.Time) < 7*24*time.Hour {
		add(attentionItem{ID: "update", Level: "warn", Title: "Pylon's last update didn't work", Detail: short(st.Message), Link: "updates"})
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Level == "err" && out[j].Level != "err" })
	return out
}

func firstGuestError(run *backup.Run) string {
	for _, g := range run.Guests {
		if g.Error != "" {
			name := g.Name
			if g.VMID != 0 {
				name = fmt.Sprintf("%d %s", g.VMID, g.Name)
			}
			return ": " + strings.TrimSpace(name) + ": " + short(g.Error)
		}
	}
	return ""
}

func short(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 180 {
		return s[:177] + "…"
	}
	return s
}

// ago says how long ago t was, in words.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
