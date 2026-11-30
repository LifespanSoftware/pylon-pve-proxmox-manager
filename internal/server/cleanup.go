package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/agent"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

// The hub cleans up its own node with s.Cleaner and every other node through
// that node's Pylon agent. The rules are the same everywhere; the last real
// cleanup of each node is kept in cleanup-state.json.

type cleanupNode struct {
	Node      string          `json:"node"`
	Role      string          `json:"role"` // hub | agent
	Connected bool            `json:"connected"`
	Version   string          `json:"version,omitempty"`
	Last      *cleanup.Report `json:"last,omitempty"`
}

type cleanupView struct {
	Settings config.Cleanup `json:"settings"`
	Nodes    []cleanupNode  `json:"nodes"`
	NextAuto *time.Time     `json:"nextAuto,omitempty"`
	Node     string         `json:"node"` // this Pylon's node
	// HasAPIToken: scheduled runs need the token to delete local backups.
	HasAPIToken bool `json:"hasApiToken"`
	Available   bool `json:"available"`
}

type cleanupState struct {
	once sync.Once
	mu   sync.Mutex
	path string
	last map[string]cleanup.Report
}

func (s *Server) cleanupState() *cleanupState {
	st := &s.cleanups
	st.once.Do(func() {
		st.last = map[string]cleanup.Report{}
		if s.DataDir == "" {
			return
		}
		st.path = filepath.Join(s.DataDir, "cleanup-state.json")
		if b, err := os.ReadFile(st.path); err == nil {
			_ = json.Unmarshal(b, &st.last)
		}
	})
	return st
}

// recordCleanup keeps rep as its node's last cleanup (previews aren't kept).
func (s *Server) recordCleanup(rep cleanup.Report) {
	if rep.DryRun || rep.Node == "" {
		return
	}
	st := s.cleanupState()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.last[rep.Node] = rep
	if st.path == "" {
		return
	}
	if b, err := json.Marshal(st.last); err == nil {
		tmp := st.path + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, st.path)
		}
	}
}

func (s *Server) lastCleanup(node string) *cleanup.Report {
	st := s.cleanupState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if r, ok := st.last[node]; ok {
		return &r
	}
	return nil
}

// cleanupNodes lists the nodes Pylon can clean: its own, then each agent's.
func (s *Server) cleanupNodes() []cleanupNode {
	self := s.Cfg.Get().PVE.Node
	out := []cleanupNode{{Node: self, Role: "hub", Connected: true, Last: s.lastCleanup(self)}}
	if s.Hub != nil {
		now := time.Now()
		var agents []cleanupNode
		for _, a := range s.Hub.Agents() {
			if a.Node == self {
				continue
			}
			agents = append(agents, cleanupNode{Node: a.Node, Role: "agent", Connected: a.Connected(now), Version: a.Version, Last: s.lastCleanup(a.Node)})
		}
		sort.Slice(agents, func(i, j int) bool { return agents[i].Node < agents[j].Node })
		out = append(out, agents...)
	}
	return out
}

// cleanNode runs a cleanup (or preview) on node: here, or through its agent.
func (s *Server) cleanNode(ctx context.Context, node string, rules config.Cleanup, auth pve.Auth, dryRun bool, trigger, user string) (cleanup.Report, error) {
	if s.Cleaner == nil {
		return cleanup.Report{}, errors.New("cleanup isn't available in this Pylon")
	}
	if node == "" || node == s.Cfg.Get().PVE.Node {
		return s.Cleaner.Run(ctx, rules, auth, dryRun, trigger, user)
	}
	if err := cleanup.Validate(rules); err != nil {
		return cleanup.Report{}, err
	}
	if s.Hub == nil || s.Hub.Executor(node) == nil {
		return cleanup.Report{}, fmt.Errorf("%s has no Pylon agent, so Pylon can't clean it up. Add one under System → Nodes", node)
	}
	return s.Hub.Cleanup(ctx, node, agent.CleanupSpec{Rules: rules, DryRun: dryRun, Trigger: trigger, User: user, Auth: auth})
}

// getCleanup serves GET /api/cleanup: the rules, each node's last cleanup and
// the next automatic one.
func (s *Server) getCleanup(w http.ResponseWriter, r *http.Request, _ *session) {
	c := s.Cfg.Get()
	v := cleanupView{Settings: c.Cleanup, Nodes: s.cleanupNodes(), Node: c.PVE.Node, HasAPIToken: c.PVE.APIToken != "", Available: s.Cleaner != nil}
	if c.Cleanup.Auto {
		t := cleanup.NextAuto(time.Now())
		v.NextAuto = &t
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
		detail = "automatic cleanup on (daily, every node)"
	}
	s.audit(r, ss.User, "cleanup.settings", "", detail, err)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.getCleanup(w, r, ss)
}

// cleanupRun serves POST /api/cleanup/preview and /api/cleanup/run?node=
// with the rules from the form (which needn't be saved yet).
func (s *Server) cleanupRun(dryRun bool) func(http.ResponseWriter, *http.Request, *session) {
	return func(w http.ResponseWriter, r *http.Request, ss *session) {
		var in config.Cleanup
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		node := r.URL.Query().Get("node")
		if node == "" {
			node = s.Cfg.Get().PVE.Node
		}
		s.mu.Lock()
		auth := ss.Auth
		s.mu.Unlock()
		rep, err := s.cleanNode(r.Context(), node, in, auth, dryRun, "manual", ss.User)
		if !dryRun {
			detail := ""
			if err == nil {
				detail = rep.Summary()
				s.recordCleanup(rep)
			}
			s.audit(r, ss.User, "cleanup.run", node, detail, err)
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

// StartCleanupLoop runs the automatic cleanup once a day on every node
// (agents included), with the API token from Settings, and records each run
// in the audit log.
func (s *Server) StartCleanupLoop(ctx context.Context) {
	if s.Cleaner == nil {
		return
	}
	go func() {
		next := cleanup.NextAuto(time.Now())
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if now.Before(next) {
					continue
				}
				next = cleanup.NextAuto(now)
				if c := s.Cfg.Get(); c.Cleanup.Auto {
					s.cleanAllNodes(ctx, c)
				}
			}
		}
	}()
}

// cleanAllNodes runs the saved rules on every node at once.
func (s *Server) cleanAllNodes(ctx context.Context, c config.Config) {
	var wg sync.WaitGroup
	for _, n := range s.cleanupNodes() {
		wg.Add(1)
		go func(node string) {
			defer wg.Done()
			rep, err := s.cleanNode(ctx, node, c.Cleanup, pve.Auth{APIToken: c.PVE.APIToken}, false, "schedule", "")
			e := AuditEntry{Time: time.Now().UTC(), User: "scheduled", Action: "cleanup.run", Object: node, OK: err == nil && rep.Failed == 0}
			if err != nil {
				e.Error = err.Error()
			} else {
				s.recordCleanup(rep)
				e.Detail = rep.Summary()
				if rep.Failed > 0 {
					e.Error = fmt.Sprintf("%d item(s) couldn't be deleted", rep.Failed)
				}
			}
			s.Audit.add(e)
		}(n.Node)
	}
	wg.Wait()
}
