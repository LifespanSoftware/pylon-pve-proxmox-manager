package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
)

// Config is an agent's pairing, kept in agent.json (0600) in its data dir.
// When that file exists, Pylon starts as an agent instead of a hub.
type Config struct {
	Hub         string    `json:"hub"` // e.g. https://pve1:8443
	ID          string    `json:"id"`  // agent id at the hub
	Secret      string    `json:"secret"`
	Node        string    `json:"node"`                  // this node's name in Proxmox
	Fingerprint string    `json:"fingerprint,omitempty"` // hub cert SHA-256; empty = normal CA checks
	PairedAt    time.Time `json:"pairedAt"`
}

func ConfigPath(dataDir string) string { return filepath.Join(dataDir, "agent.json") }

func LoadConfig(dataDir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(ConfigPath(dataDir))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", ConfigPath(dataDir), err)
	}
	return c, nil
}

func SaveConfig(dataDir string, c Config) error {
	if err := os.MkdirAll(dataDir, 0o711); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := ConfigPath(dataDir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ConfigPath(dataDir))
}

// NormFingerprint turns "AB:CD:…" or "abcd…" into lower-case hex.
func NormFingerprint(fp string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "", "-", "").Replace(strings.TrimSpace(fp)))
}

// CertFingerprint is the SHA-256 of a DER certificate, as AB:CD:… .
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	var sb strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			sb.WriteByte(':')
		}
		sb.WriteString(h[i : i+2])
	}
	return sb.String()
}

// httpClient pins the hub's certificate when a fingerprint is given (the hub
// normally uses the node's self-signed Proxmox certificate), and otherwise
// checks it against the system's CAs (a hub behind a proxy with a public one).
func httpClient(fingerprint string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if fp := NormFingerprint(fingerprint); fp != "" {
		tr.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // replaced by the pin check below
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("hub sent no certificate")
				}
				got := NormFingerprint(CertFingerprint(cs.PeerCertificates[0].Raw))
				if got != fp {
					return fmt.Errorf("the hub's certificate (%s) isn't the one this agent was paired with: if the hub's certificate changed, pair again", CertFingerprint(cs.PeerCertificates[0].Raw))
				}
				return nil
			},
		}
	}
	return &http.Client{Transport: tr}
}

func post(ctx context.Context, c *http.Client, url, auth string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != 200 {
		var e struct{ Error string }
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return &HubError{Status: resp.StatusCode, Msg: e.Error}
		}
		return &HubError{Status: resp.StatusCode, Msg: strings.TrimSpace(resp.Status)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

type HubError struct {
	Status int
	Msg    string
}

func (e *HubError) Error() string { return "hub: " + e.Msg }

// Pair exchanges a one-time code from the hub for this agent's credentials.
func Pair(ctx context.Context, hub, code, fingerprint, node, version string) (Config, error) {
	hub = strings.TrimRight(strings.TrimSpace(hub), "/")
	u, err := url.Parse(hub)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Config{}, fmt.Errorf("%q isn't a hub address like https://pve1:8443", hub)
	}
	var out PairResponse
	err = post(ctx, httpClient(fingerprint), hub+"/agent/v1/pair", "", PairRequest{Code: code, Node: node, Version: version, Protocol: Protocol}, &out)
	if err != nil {
		return Config{}, err
	}
	return Config{Hub: hub, ID: out.ID, Secret: out.Secret, Node: out.Node, Fingerprint: NormFingerprint(fingerprint), PairedAt: time.Now().UTC()}, nil
}

// Agent runs tasks from the hub with a local executor.
type Agent struct {
	Cfg  Config
	Exec backup.Executor
	// Cleaner cleans this node up when the hub asks (nil: it can't).
	Cleaner *cleanup.Cleaner
	Version string
	// FlushEvery is how often progress goes to the hub (default 1 s).
	FlushEvery time.Duration

	// StatusFile, if set, is rewritten after every poll and task change so
	// pylon-update can tell the agent is up (after a restart) and whether
	// it's busy (it won't restart Pylon mid-task).
	StatusFile string

	http      *http.Client
	mu        sync.Mutex
	running   map[string]context.CancelFunc
	started   time.Time
	connected bool
}

// Status is what an agent writes to its status file. The *Unix fields are
// for the shell script; the file is one line of JSON.
type Status struct {
	Node          string    `json:"node"`
	Version       string    `json:"version"`
	PID           int       `json:"pid"`
	Started       time.Time `json:"started"`
	StartedUnix   int64     `json:"startedUnix"`
	HeartbeatUnix int64     `json:"heartbeatUnix"`
	Connected     bool      `json:"connected"`
	Busy          int       `json:"busy"` // tasks running
}

func (a *Agent) writeStatus() {
	if a.StatusFile == "" {
		return
	}
	a.mu.Lock()
	st := Status{Node: a.Cfg.Node, Version: a.Version, PID: os.Getpid(), Started: a.started.UTC(), StartedUnix: a.started.Unix(),
		HeartbeatUnix: time.Now().Unix(), Connected: a.connected, Busy: len(a.running)}
	a.mu.Unlock()
	b, _ := json.Marshal(st)
	tmp := a.StatusFile + ".tmp"
	if os.WriteFile(tmp, append(b, '\n'), 0o644) == nil {
		_ = os.Rename(tmp, a.StatusFile)
	}
}

// ReadStatus reads an agent's status file.
func ReadStatus(path string) (Status, error) {
	var st Status
	b, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func (a *Agent) authHeader() string { return a.Cfg.ID + "." + a.Cfg.Secret }

// Run polls the hub until ctx ends, retrying with back-off when it can't
// reach it. It returns early only if the hub says this agent isn't paired.
func (a *Agent) Run(ctx context.Context) error {
	a.http = httpClient(a.Cfg.Fingerprint)
	a.running = map[string]context.CancelFunc{}
	a.started = time.Now()
	a.writeStatus()
	if a.FlushEvery == 0 {
		a.FlushEvery = time.Second
	}
	log.Printf("Pylon agent for node %s, hub %s", a.Cfg.Node, a.Cfg.Hub)
	backoff, failing := time.Second, false
	for ctx.Err() == nil {
		a.mu.Lock()
		ids := make([]string, 0, len(a.running))
		for id := range a.running {
			ids = append(ids, id)
		}
		a.mu.Unlock()
		pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		var resp PollResponse
		err := post(pctx, a.http, a.Cfg.Hub+"/agent/v1/poll", a.authHeader(),
			PollRequest{Protocol: Protocol, Version: a.Version, Node: a.Cfg.Node, Running: ids}, &resp)
		cancel()
		a.mu.Lock()
		a.connected = err == nil
		a.mu.Unlock()
		a.writeStatus()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			var he *HubError
			if errors.As(err, &he) && he.Status == 401 {
				return err
			}
			if !failing {
				log.Printf("can't reach the hub: %v (retrying)", err)
				failing = true
			}
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		if failing {
			log.Printf("connected to the hub again")
			failing = false
		}
		backoff = time.Second
		for _, id := range resp.Cancel {
			a.mu.Lock()
			if c := a.running[id]; c != nil {
				c()
			}
			a.mu.Unlock()
		}
		for _, t := range resp.Tasks {
			a.start(ctx, t)
		}
	}
	return ctx.Err()
}

// taskEvents buffers what the executor reports until the next flush.
type taskEvents struct {
	mu    sync.Mutex
	logs  []string
	bytes atomic.Int64
}

func (e *taskEvents) Logf(format string, a ...any) {
	e.mu.Lock()
	e.logs = append(e.logs, fmt.Sprintf(format, a...))
	e.mu.Unlock()
}

func (e *taskEvents) AddBytes(n int64) { e.bytes.Add(n) }

func (e *taskEvents) take() EventsRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := EventsRequest{Logs: e.logs, Bytes: e.bytes.Swap(0)}
	e.logs = nil
	return r
}

func (a *Agent) start(ctx context.Context, t Task) {
	tctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.running[t.ID] = cancel
	a.mu.Unlock()
	a.writeStatus()
	ev := &taskEvents{}
	url := a.Cfg.Hub + "/agent/v1/tasks/" + t.ID + "/events"
	send := func(req EventsRequest) error {
		sctx, c := context.WithTimeout(ctx, 30*time.Second)
		defer c()
		var resp EventsResponse
		if err := post(sctx, a.http, url, a.authHeader(), req, &resp); err != nil {
			return err
		}
		if resp.Cancel {
			cancel()
		}
		return nil
	}
	stop := make(chan struct{})
	go func() { // progress
		tick := time.NewTicker(a.FlushEvery)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if req := ev.take(); len(req.Logs) > 0 || req.Bytes > 0 {
					if err := send(req); err != nil { // keep it for the next try
						ev.mu.Lock()
						ev.logs = append(req.Logs, ev.logs...)
						ev.mu.Unlock()
						ev.bytes.Add(req.Bytes)
					}
				} else {
					_ = send(EventsRequest{}) // heartbeat, and a chance to hear "cancel"
				}
			}
		}
	}()
	go func() {
		defer func() {
			a.mu.Lock()
			delete(a.running, t.ID)
			a.mu.Unlock()
			a.writeStatus()
			cancel()
		}()
		var done Done
		switch t.Kind {
		case "backup":
			if t.Backup == nil {
				done.Error = "empty backup task"
				break
			}
			res, err := a.Exec.Backup(tctx, *t.Backup, ev)
			if err != nil {
				done.Error = err.Error()
			} else {
				done.Backup = &res
			}
		case "restore":
			if t.Restore == nil {
				done.Error = "empty restore task"
				break
			}
			if err := a.Exec.Restore(tctx, *t.Restore, ev); err != nil {
				done.Error = err.Error()
			}
		case "library":
			if t.Library == nil {
				done.Error = "empty library task"
				break
			}
			res, err := a.Exec.Library(tctx, *t.Library, ev)
			if err != nil {
				done.Error = err.Error()
			} else {
				done.Library = &res
			}
		case "host":
			if t.Host == nil {
				done.Error = "empty host config task"
				break
			}
			res, err := a.Exec.HostConfig(tctx, *t.Host, ev)
			if err != nil {
				done.Error = err.Error()
			} else {
				done.Host = &res
			}
		case "cleanup":
			if t.Cleanup == nil || a.Cleaner == nil {
				done.Error = "this agent can't clean up its node"
				break
			}
			c := t.Cleanup
			rep, err := a.Cleaner.Run(tctx, c.Rules, c.Auth, c.DryRun, c.Trigger, c.User)
			if err != nil {
				done.Error = err.Error()
			} else {
				done.Cleanup = &rep
			}
		default:
			done.Error = "this agent doesn't know task kind " + t.Kind + ": update Pylon on " + a.Cfg.Node
		}
		if tctx.Err() != nil && done.Error == "" && ctx.Err() == nil {
			done.Error = "cancelled"
		}
		close(stop)
		final := ev.take()
		final.Done = &done
		// The result matters: keep trying for a while if the hub is away.
		for i, wait := 0, time.Second; i < 12; i++ {
			if err := send(final); err == nil {
				return
			} else if i == 0 {
				log.Printf("task %s finished but the hub can't be reached: %v (retrying)", t.ID, err)
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
			wait = min(wait*2, 30*time.Second)
		}
	}()
}
