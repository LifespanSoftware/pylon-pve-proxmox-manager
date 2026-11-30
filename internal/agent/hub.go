package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
)

// AgentInfo is one paired agent as the hub knows it.
type AgentInfo struct {
	ID         string    `json:"id"`
	Node       string    `json:"node"`
	SecretHash string    `json:"secretHash"`
	PairedAt   time.Time `json:"pairedAt"`
	PairedBy   string    `json:"pairedBy,omitempty"`
	Version    string    `json:"version,omitempty"`
	LastSeen   time.Time `json:"lastSeen,omitzero"`
	Remote     string    `json:"remote,omitempty"`
}

// Connected: the agent polled recently.
func (a AgentInfo) Connected(now time.Time) bool {
	return !a.LastSeen.IsZero() && now.Sub(a.LastSeen) < 75*time.Second
}

type pairCode struct {
	code    string
	expires time.Time
	by      string
}

type pending struct {
	task     Task
	agentID  string
	ev       backup.Events
	done     chan Done
	queued   time.Time
	picked   time.Time
	last     time.Time // last event from the agent
	cancel   bool
	finished bool
}

// Hub tracks paired agents and hands them tasks.
type Hub struct {
	path string

	// Timeouts; tests shorten them.
	PollWait       time.Duration // how long a poll waits for work
	PickupTimeout  time.Duration // a queued task fails if no agent takes it
	SilenceTimeout time.Duration // a running task fails if its agent goes quiet
	CodeLife       time.Duration

	// OnPaired is called after an agent pairs (for the audit log).
	OnPaired func(r *http.Request, a AgentInfo)

	mu          sync.Mutex
	agents      map[string]*AgentInfo
	codes       map[string]*pairCode
	failedPairs int
	tasks       map[string]*pending
	wake        map[string]chan struct{}
}

// NewHub loads paired agents from agents.json in dataDir ("" keeps them in memory).
func NewHub(dataDir string) *Hub {
	h := &Hub{PollWait: 25 * time.Second, PickupTimeout: 90 * time.Second, SilenceTimeout: 3 * time.Minute,
		CodeLife: 15 * time.Minute, agents: map[string]*AgentInfo{}, codes: map[string]*pairCode{},
		tasks: map[string]*pending{}, wake: map[string]chan struct{}{}}
	if dataDir != "" {
		h.path = filepath.Join(dataDir, "agents.json")
		if b, err := os.ReadFile(h.path); err == nil {
			var list []*AgentInfo
			if json.Unmarshal(b, &list) == nil {
				for _, a := range list {
					a.LastSeen = time.Time{} // unknown until it polls again
					h.agents[a.ID] = a
				}
			}
		}
	}
	return h
}

func (h *Hub) saveLocked() {
	if h.path == "" {
		return
	}
	list := make([]*AgentInfo, 0, len(h.agents))
	for _, a := range h.agents {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Node < list[j].Node })
	b, _ := json.MarshalIndent(list, "", "  ")
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, h.path)
	}
}

// Agents lists paired agents (without secret hashes).
func (h *Hub) Agents() []AgentInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]AgentInfo, 0, len(h.agents))
	for _, a := range h.agents {
		c := *a
		c.SecretHash = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out
}

func (h *Hub) agentForNode(node string) *AgentInfo {
	for _, a := range h.agents {
		if a.Node == node {
			return a
		}
	}
	return nil
}

// Remove unpairs an agent. Its tasks fail; its secret stops working.
func (h *Hub) Remove(id string) (AgentInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a, ok := h.agents[id]
	if !ok {
		return AgentInfo{}, false
	}
	delete(h.agents, id)
	for _, p := range h.tasks {
		if p.agentID == id {
			h.finishLocked(p, Done{Error: "the agent on " + a.Node + " was removed"})
		}
	}
	h.saveLocked()
	return *a, true
}

// ---- pairing ----

const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O, 1/I

func normCode(c string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(c)))
}

// NewCode makes a one-time pairing code, valid for CodeLife.
func (h *Hub) NewCode(by string) (string, time.Time) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	var sb strings.Builder
	for i, x := range b {
		if i == 4 {
			sb.WriteByte('-')
		}
		sb.WriteByte(codeAlphabet[int(x)%len(codeAlphabet)])
	}
	code := sb.String()
	exp := time.Now().Add(h.CodeLife)
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, c := range h.codes {
		if time.Now().After(c.expires) {
			delete(h.codes, k)
		}
	}
	h.codes[normCode(code)] = &pairCode{code: code, expires: exp, by: by}
	h.failedPairs = 0
	return code, exp
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Pair turns a valid code into a new agent for node. An agent already paired
// for that node is replaced.
func (h *Hub) Pair(code, node, version string) (AgentInfo, string, error) {
	node = strings.TrimSpace(node)
	if node == "" || strings.ContainsAny(node, "/ \t") {
		return AgentInfo{}, "", errors.New("the agent must say which node it's on")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failedPairs >= 20 {
		return AgentInfo{}, "", errors.New("too many wrong pairing codes: make a new code in Pylon")
	}
	c, ok := h.codes[normCode(code)]
	if !ok || time.Now().After(c.expires) {
		h.failedPairs++
		return AgentInfo{}, "", errors.New("that pairing code is wrong or has expired: make a new one in Pylon under System → Nodes")
	}
	delete(h.codes, normCode(code))
	if old := h.agentForNode(node); old != nil {
		delete(h.agents, old.ID)
	}
	secret := randHex(32)
	a := &AgentInfo{ID: randHex(6), Node: node, SecretHash: hashSecret(secret), PairedAt: time.Now().UTC(), PairedBy: c.by, Version: version}
	h.agents[a.ID] = a
	h.saveLocked()
	return *a, secret, nil
}

// ---- dispatch (hub side of an Executor) ----

// Executor returns an executor that runs work on node's agent, or nil if no
// agent is paired for that node.
func (h *Hub) Executor(node string) backup.Executor {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.agentForNode(node)
	if a == nil {
		return nil
	}
	return &remote{h: h, node: node}
}

type remote struct {
	h    *Hub
	node string
}

func (x *remote) Backup(ctx context.Context, spec backup.BackupSpec, ev backup.Events) (backup.BackupResult, error) {
	d, err := x.h.dispatch(ctx, x.node, Task{Kind: "backup", Backup: &spec}, ev)
	if err != nil {
		return backup.BackupResult{}, err
	}
	if d.Backup == nil {
		return backup.BackupResult{}, errors.New("the agent reported no result")
	}
	return *d.Backup, nil
}

func (x *remote) Library(ctx context.Context, spec backup.LibrarySpec, ev backup.Events) (backup.LibraryResult, error) {
	d, err := x.h.dispatch(ctx, x.node, Task{Kind: "library", Library: &spec}, ev)
	if err != nil {
		return backup.LibraryResult{}, oldAgent(err, x.node)
	}
	if d.Library == nil {
		return backup.LibraryResult{}, errors.New("the agent reported no result")
	}
	return *d.Library, nil
}

func (x *remote) HostConfig(ctx context.Context, spec backup.HostSpec, ev backup.Events) (backup.HostResult, error) {
	d, err := x.h.dispatch(ctx, x.node, Task{Kind: "host", Host: &spec}, ev)
	if err != nil {
		return backup.HostResult{}, oldAgent(err, x.node)
	}
	if d.Host == nil {
		return backup.HostResult{}, errors.New("the agent reported no result")
	}
	return *d.Host, nil
}

// oldAgent turns "doesn't know task kind" from an agent that predates a
// feature into advice.
func oldAgent(err error, node string) error {
	if strings.Contains(err.Error(), "doesn't know task kind") {
		return fmt.Errorf("the agent on %s runs an older Pylon; update Pylon on %s first", node, node)
	}
	return err
}

func (x *remote) Restore(ctx context.Context, spec backup.RestoreSpec, ev backup.Events) error {
	_, err := x.h.dispatch(ctx, x.node, Task{Kind: "restore", Restore: &spec}, ev)
	return err
}

// discard is Events for tasks without a log (cleanups report at the end).
type discard struct{}

func (discard) Logf(string, ...any) {}
func (discard) AddBytes(int64)      {}

// Cleanup runs a cleanup (or a preview) on node's agent and returns its report.
func (h *Hub) Cleanup(ctx context.Context, node string, spec CleanupSpec) (cleanup.Report, error) {
	d, err := h.dispatch(ctx, node, Task{Kind: "cleanup", Cleanup: &spec}, discard{})
	if err != nil {
		return cleanup.Report{}, oldAgent(err, node)
	}
	if d.Cleanup == nil {
		return cleanup.Report{}, errors.New("the agent reported no result")
	}
	return *d.Cleanup, nil
}

func (h *Hub) dispatch(ctx context.Context, node string, t Task, ev backup.Events) (Done, error) {
	h.mu.Lock()
	a := h.agentForNode(node)
	if a == nil {
		h.mu.Unlock()
		return Done{}, fmt.Errorf("no agent on node %s", node)
	}
	t.ID = randHex(8)
	p := &pending{task: t, agentID: a.ID, ev: ev, done: make(chan Done, 1), queued: time.Now()}
	h.tasks[t.ID] = p
	h.wakeLocked(a.ID)
	connected := a.Connected(time.Now())
	h.mu.Unlock()
	if !connected {
		ev.Logf("Waiting for the agent on %s to connect…", node)
	}

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var cancelledAt time.Time
	for {
		select {
		case d := <-p.done:
			if d.Error != "" {
				return d, errors.New(d.Error)
			}
			return d, nil
		case <-ctx.Done():
			if cancelledAt.IsZero() {
				cancelledAt = time.Now()
				h.mu.Lock()
				p.cancel = true
				if p.picked.IsZero() {
					h.finishLocked(p, Done{Error: "cancelled"})
				}
				h.mu.Unlock()
			}
		case <-tick.C:
		}
		h.mu.Lock()
		now := time.Now()
		ag := h.agents[p.agentID]
		switch {
		case p.finished:
		case !cancelledAt.IsZero() && now.Sub(cancelledAt) > 30*time.Second:
			h.finishLocked(p, Done{Error: "cancelled (the agent on " + node + " didn't confirm)"})
		case p.picked.IsZero() && now.Sub(p.queued) > h.PickupTimeout:
			why := "isn't connected"
			if ag != nil && !ag.LastSeen.IsZero() {
				why = "was last seen " + now.Sub(ag.LastSeen).Round(time.Second).String() + " ago"
			}
			h.finishLocked(p, Done{Error: fmt.Sprintf("the Pylon agent on %s %s, so it couldn't run this. Check `systemctl status pylon` on %s", node, why, node)})
		case !p.picked.IsZero() && now.Sub(p.last) > h.SilenceTimeout && (ag == nil || now.Sub(ag.LastSeen) > h.SilenceTimeout):
			h.finishLocked(p, Done{Error: "lost contact with the agent on " + node + " while it was working"})
		}
		h.mu.Unlock()
	}
}

func (h *Hub) finishLocked(p *pending, d Done) {
	if p.finished {
		return
	}
	p.finished = true
	delete(h.tasks, p.task.ID)
	p.done <- d
}

func (h *Hub) wakeLocked(agentID string) {
	ch := h.wake[agentID]
	if ch == nil {
		ch = make(chan struct{}, 1)
		h.wake[agentID] = ch
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// ---- HTTP (agent-facing) ----

// Handler serves /agent/v1/*. It needs no session: agents use their secret.
func (h *Hub) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /agent/v1/pair", h.handlePair)
	m.HandleFunc("POST /agent/v1/poll", h.handlePoll)
	m.HandleFunc("POST /agent/v1/tasks/{id}/events", h.handleEvents)
	return m
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(v)
}

func remoteIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

func (h *Hub) handlePair(w http.ResponseWriter, r *http.Request) {
	var in PairRequest
	if err := decode(r, &in); err != nil {
		errJSON(w, 400, "bad request")
		return
	}
	if in.Protocol != Protocol {
		errJSON(w, http.StatusUpgradeRequired, fmt.Sprintf("this agent speaks protocol %d and the hub speaks %d: install the same Pylon version on both", in.Protocol, Protocol))
		return
	}
	a, secret, err := h.Pair(in.Code, in.Node, in.Version)
	if err != nil {
		errJSON(w, 403, err.Error())
		return
	}
	if h.OnPaired != nil {
		h.OnPaired(r, a)
	}
	writeJSON(w, 200, PairResponse{ID: a.ID, Secret: secret, Node: a.Node})
}

// auth returns the agent making the request, updating when it was last seen.
func (h *Hub) auth(w http.ResponseWriter, r *http.Request) *AgentInfo {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id, secret, ok2 := strings.Cut(tok, ".")
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.agents[id]
	if !ok || !ok2 || a == nil || subtle.ConstantTimeCompare([]byte(hashSecret(secret)), []byte(a.SecretHash)) != 1 {
		errJSON(w, 401, "this agent isn't paired with this hub (it may have been removed): pair it again")
		return nil
	}
	a.LastSeen, a.Remote = time.Now(), remoteIP(r)
	return a
}

func (h *Hub) handlePoll(w http.ResponseWriter, r *http.Request) {
	a := h.auth(w, r)
	if a == nil {
		return
	}
	var in PollRequest
	if err := decode(r, &in); err != nil {
		errJSON(w, 400, "bad request")
		return
	}
	if in.Protocol != Protocol {
		errJSON(w, http.StatusUpgradeRequired, fmt.Sprintf("this agent speaks protocol %d and the hub speaks %d: update Pylon on %s", in.Protocol, Protocol, a.Node))
		return
	}
	running := map[string]bool{}
	for _, id := range in.Running {
		running[id] = true
	}
	h.mu.Lock()
	if in.Version != "" && in.Version != a.Version {
		a.Version = in.Version
		h.saveLocked()
	}
	// Tasks the agent took but no longer runs: it restarted mid-task.
	for _, p := range h.tasks {
		if p.agentID == a.ID && !p.picked.IsZero() && !running[p.task.ID] && time.Since(p.picked) > 10*time.Second {
			h.finishLocked(p, Done{Error: "the agent on " + a.Node + " restarted while it was working"})
		}
	}
	h.mu.Unlock()

	deadline := time.NewTimer(h.PollWait)
	defer deadline.Stop()
	for {
		h.mu.Lock()
		resp := PollResponse{Tasks: []Task{}, Cancel: []string{}}
		for _, p := range h.tasks {
			if p.agentID != a.ID {
				continue
			}
			if p.picked.IsZero() && !p.cancel {
				p.picked, p.last = time.Now(), time.Now()
				resp.Tasks = append(resp.Tasks, p.task)
			} else if p.cancel && running[p.task.ID] {
				resp.Cancel = append(resp.Cancel, p.task.ID)
			}
		}
		ch := h.wake[a.ID]
		if ch == nil {
			ch = make(chan struct{}, 1)
			h.wake[a.ID] = ch
		}
		h.mu.Unlock()
		if len(resp.Tasks) > 0 || len(resp.Cancel) > 0 {
			writeJSON(w, 200, resp)
			return
		}
		select {
		case <-ch:
		case <-deadline.C:
			writeJSON(w, 200, resp)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (h *Hub) handleEvents(w http.ResponseWriter, r *http.Request) {
	a := h.auth(w, r)
	if a == nil {
		return
	}
	var in EventsRequest
	if err := decode(r, &in); err != nil {
		errJSON(w, 400, "bad request")
		return
	}
	h.mu.Lock()
	p := h.tasks[r.PathValue("id")]
	if p == nil || p.agentID != a.ID {
		h.mu.Unlock()
		// Finished or cancelled on the hub already: tell the agent to stop.
		writeJSON(w, 200, EventsResponse{Cancel: true})
		return
	}
	p.last = time.Now()
	ev, cancel := p.ev, p.cancel
	h.mu.Unlock()
	for _, l := range in.Logs {
		ev.Logf("%s", l)
	}
	if in.Bytes > 0 {
		ev.AddBytes(in.Bytes)
	}
	if in.Done != nil {
		h.mu.Lock()
		h.finishLocked(p, *in.Done)
		h.mu.Unlock()
	}
	writeJSON(w, 200, EventsResponse{Cancel: cancel})
}
