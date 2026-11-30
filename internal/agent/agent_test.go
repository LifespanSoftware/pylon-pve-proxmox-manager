package agent

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

type env struct {
	t      *testing.T
	dir    string
	cs     *config.Store
	run    *backup.Runner
	hub    *Hub
	hubURL string
	pveURL string
	vz     string
}

// newEnv: a hub on pve1 (fake PVE, fake vzdump, in-memory S3) with a real
// HTTP endpoint for agents. The demo cluster has 100-106 on pve1, 200-203 on pve2.
func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	vz := filepath.Join(dir, "vzdump")
	_ = os.WriteFile(vz, []byte("#!/bin/sh\necho 'INFO: fake vzdump' >&2\nhead -c 2000000 /dev/urandom\n"), 0o755)
	s3addr, err := demo.StartS3("bkt")
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := config.Open(filepath.Join(dir, "config.json"))
	pveURL := demo.NewPVE().Start()
	_ = cs.Update(func(c *config.Config) error {
		c.PVE = config.PVE{URL: pveURL, Node: "pve1", DumpDir: filepath.Join(dir, "dump"), DumpStorage: "local", VzdumpPath: vz}
		c.Targets = []config.Target{{ID: "t", Name: "t", Endpoint: s3addr, Bucket: "bkt", Prefix: "p", AccessKey: "a", SecretKey: "b",
			PathStyle: true, Region: "us-east-1", PartSizeMB: 5}}
		return nil
	})
	hub := NewHub(filepath.Join(dir, "hub"))
	_ = os.MkdirAll(filepath.Join(dir, "hub"), 0o700)
	hub.PollWait = 300 * time.Millisecond
	srv := httptest.NewServer(hub.Handler())
	t.Cleanup(srv.Close)
	r := backup.NewRunner(cs, pve.New(pveURL, false), dir)
	r.Remote = hub.Executor
	return &env{t: t, dir: dir, cs: cs, run: r, hub: hub, hubURL: srv.URL, pveURL: pveURL, vz: vz}
}

// startAgent pairs and runs an agent for node; cancel stops it.
func (e *env) startAgent(node string) (Config, context.CancelFunc) {
	e.t.Helper()
	code, _ := e.hub.NewCode("root@pam")
	cfg, err := Pair(context.Background(), e.hubURL, code, "", node, "test")
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	data := filepath.Join(e.dir, "agent-"+node)
	_ = os.MkdirAll(data, 0o711)
	ex := &backup.LocalExecutor{PVE: pve.New(e.pveURL, false), DataDir: data,
		Conf: func() config.PVE {
			return config.PVE{Node: node, VzdumpPath: e.vz, DumpDir: filepath.Join(data, "dump"), DumpStorage: "local"}
		}}
	logs := filepath.Join(data, "var-log")
	cl := &cleanup.Cleaner{Paths: cleanup.Paths{LogDir: logs, JournalDir: filepath.Join(logs, "journal"), TaskDir: filepath.Join(logs, "pve/tasks")},
		PVE: pve.New(e.pveURL, false), Node: func() string { return node }, SkipShared: true}
	ex.HostRoot = filepath.Join(data, "host")
	demo.SeedHost(ex.HostRoot, node)
	a := &Agent{Cfg: cfg, Exec: ex, Cleaner: cl, Version: "test", FlushEvery: 100 * time.Millisecond}
	go func() { _ = a.Run(ctx) }()
	return cfg, cancel
}

func (e *env) wait(id string) *backup.Run {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if run, _ := e.run.Get(id); run.Status != "running" {
			return run
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatal("run didn't finish")
	return nil
}

var token = pve.Auth{APIToken: "root@pam!pylon=good"}

func TestBackupAndRestoreThroughAgent(t *testing.T) {
	e := newEnv(t)
	_, stop := e.startAgent("pve2")
	defer stop()

	job := config.Job{ID: "j", Name: "Both nodes", TargetID: "t", VMIDs: []int{100, 200}, EncryptPassphrase: "pw",
		Retention: config.Retention{KeepLast: 1}}
	id, err := e.run.StartJob(job, token, "manual", "test")
	if err != nil {
		t.Fatal(err)
	}
	run := e.wait(id)
	if run.Status != "ok" {
		full, _ := e.run.Get(id)
		t.Fatalf("status %s:\n%s", run.Status, strings.Join(full.Log, "\n"))
	}
	keys := map[int]string{}
	for _, g := range run.Guests {
		keys[g.VMID] = g.Key
		if g.Bytes < 2000000 {
			t.Errorf("guest %d: %d bytes", g.VMID, g.Bytes)
		}
	}
	if !strings.HasPrefix(keys[100], "pve1/") || !strings.HasPrefix(keys[200], "pve2/") {
		t.Fatalf("keys: %v (each node writes under its own name)", keys)
	}
	full, _ := e.run.Get(id)
	if log := strings.Join(full.Log, "\n"); !strings.Contains(log, "on pve2") || !strings.Contains(log, "fake vzdump") {
		t.Errorf("agent's log lines didn't reach the run:\n%s", log)
	}
	st, _ := s3store.New(e.cs.Get().Targets[0])
	if m, err := st.GetManifest(context.Background(), keys[200]); err != nil || m.Node != "pve2" || m.Encryption != "age-scrypt" {
		t.Errorf("manifest from the agent: %+v %v", m, err)
	}

	// Restore onto pve2 runs on the agent.
	rid, err := e.run.StartRestore(backup.RestoreOptions{TargetID: "t", Key: keys[200], VMID: 777, Node: "pve2", Passphrase: "pw"}, token, "test")
	if err != nil {
		t.Fatal(err)
	}
	rr := e.wait(rid)
	full, _ = e.run.Get(rid)
	if rr.Status != "ok" || !strings.Contains(strings.Join(full.Log, "\n"), "Restored as 777 on pve2") {
		t.Fatalf("restore %s:\n%s", rr.Status, strings.Join(full.Log, "\n"))
	}
	// Overwriting a guest that lives on another node is refused up front.
	rid, _ = e.run.StartRestore(backup.RestoreOptions{TargetID: "t", Key: keys[200], VMID: 100, Node: "pve2", Force: true, Passphrase: "pw"}, token, "test")
	if rr := e.wait(rid); rr.Status != "error" || !strings.Contains(rr.Guests[0].Error, "is on node pve1") {
		t.Errorf("overwrite across nodes: %s %q", rr.Status, rr.Guests[0].Error)
	}
	// A node without an agent can't be restored to.
	if _, err := e.run.StartRestore(backup.RestoreOptions{TargetID: "t", Key: keys[200], VMID: 778, Node: "pve3", Passphrase: "pw"}, token, "test"); err == nil || !strings.Contains(err.Error(), "no Pylon on node pve3") {
		t.Errorf("restore to pve3: %v", err)
	}
}

func TestAgentFailures(t *testing.T) {
	e := newEnv(t)
	e.hub.PickupTimeout = 1 * time.Second

	// Wrong code, wrong protocol.
	if _, err := Pair(context.Background(), e.hubURL, "WRONG-CODE", "", "pve2", "test"); err == nil || !strings.Contains(err.Error(), "wrong or has expired") {
		t.Errorf("wrong code: %v", err)
	}
	code, _ := e.hub.NewCode("x")
	if _, err := Pair(context.Background(), e.hubURL, strings.ToLower(code), "", "pve2", "test"); err != nil {
		t.Errorf("codes ignore case: %v", err)
	}
	if _, err := Pair(context.Background(), e.hubURL, code, "", "pve2", "test"); err == nil {
		t.Error("a code works only once")
	}

	// Paired but not running: the task fails after the pickup timeout with a hint.
	job := config.Job{ID: "j", Name: "j", TargetID: "t", VMIDs: []int{200}}
	id, _ := e.run.StartJob(job, token, "manual", "")
	if run := e.wait(id); run.Status != "error" || !strings.Contains(run.Guests[0].Error, "isn't connected") {
		t.Errorf("offline agent: %s %+v", run.Status, run.Guests[0])
	}

	// Cancel reaches the agent.
	_ = os.WriteFile(e.vz, []byte("#!/bin/sh\necho 'INFO: slow' >&2\nsleep 30\n"), 0o755)
	agentCfg, stop := e.startAgent("pve2")
	defer stop()
	id, _ = e.run.StartJob(job, token, "manual", "")
	time.Sleep(700 * time.Millisecond)
	e.run.Cancel(id)
	start := time.Now()
	run := e.wait(id)
	if run.Status == "ok" || time.Since(start) > 10*time.Second {
		t.Errorf("cancel: %s after %s", run.Status, time.Since(start))
	}

	// "All guests" jobs include pve2 now; a removed agent is refused.
	agents := e.hub.Agents()
	if len(agents) != 1 || agents[0].Node != "pve2" || !agents[0].Connected(time.Now()) || agents[0].Version != "test" {
		t.Fatalf("agents: %+v", agents)
	}
	e.hub.Remove(agents[0].ID)
	if e.hub.Executor("pve2") != nil {
		t.Error("removed agent still used")
	}
	err := post(context.Background(), httpClient(""), e.hubURL+"/agent/v1/poll", agentCfg.ID+"."+agentCfg.Secret,
		PollRequest{Protocol: Protocol, Node: "pve2"}, &PollResponse{})
	if he, ok := err.(*HubError); !ok || he.Status != 401 {
		t.Errorf("removed agent polling: %v", err)
	}
	// An agent speaking another protocol is told to update.
	err = post(context.Background(), httpClient(""), e.hubURL+"/agent/v1/pair", "", PairRequest{Code: "x", Node: "pve5", Protocol: Protocol + 1}, nil)
	if he, ok := err.(*HubError); !ok || he.Status != 426 {
		t.Errorf("protocol mismatch: %v", err)
	}
}

func TestHubPersistsAgentsAndPinsCert(t *testing.T) {
	dir := t.TempDir()
	h := NewHub(dir)
	code, _ := h.NewCode("alice@pve")
	a, secret, err := h.Pair(code, "pve2", "v1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "agents.json"))
	if strings.Contains(string(b), secret) {
		t.Fatal("agents.json holds the secret")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "agents.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("agents.json mode %v", fi.Mode().Perm())
	}
	h2 := NewHub(dir)
	if got := h2.Agents(); len(got) != 1 || got[0].ID != a.ID || got[0].PairedBy != "alice@pve" || got[0].SecretHash != "" {
		t.Fatalf("reloaded: %+v", got)
	}
	// Pairing the same node again replaces the old agent.
	code, _ = h2.NewCode("x")
	b2, _, _ := h2.Pair(code, "pve2", "v2")
	if got := h2.Agents(); len(got) != 1 || got[0].ID != b2.ID {
		t.Fatalf("re-pair: %+v", got)
	}

	// TLS pin: right fingerprint connects, wrong one is refused.
	srv := httptest.NewTLSServer(h2.Handler())
	defer srv.Close()
	fp := CertFingerprint(srv.Certificate().Raw)
	code, _ = h2.NewCode("x")
	if _, err := Pair(context.Background(), srv.URL, code, fp, "pve3", "v"); err != nil {
		t.Fatalf("pinned pair: %v", err)
	}
	code, _ = h2.NewCode("x")
	if _, err := Pair(context.Background(), srv.URL, code, strings.Repeat("ab", 32), "pve4", "v"); err == nil || !strings.Contains(err.Error(), "isn't the one") {
		t.Fatalf("wrong pin: %v", err)
	}
}

func TestCleanupThroughAgent(t *testing.T) {
	e := newEnv(t)
	_, stop := e.startAgent("pve2")
	defer stop()

	// An old rotated log and a live one on pve2.
	logs := filepath.Join(e.dir, "agent-pve2", "var-log")
	_ = os.MkdirAll(logs, 0o755)
	old := time.Now().Add(-60 * 24 * time.Hour)
	for _, f := range []string{"syslog", "syslog.3.gz"} {
		p := filepath.Join(logs, f)
		_ = os.WriteFile(p, []byte("x"), 0o644)
		_ = os.Chtimes(p, old, old)
	}
	rules := config.Cleanup{Logs: config.AgeRule{Enabled: true, Days: 30},
		Backups: config.BackupCleanup{Enabled: true, Days: 30, KeepPerGuest: 2}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	prev, err := e.hub.Cleanup(ctx, "pve2", CleanupSpec{Rules: rules, DryRun: true, Trigger: "manual", Auth: token})
	if err != nil {
		t.Fatal(err)
	}
	// pve2's demo storage has weekly backups of 200; with keep 2, the three
	// older than 30 days go.
	if prev.Node != "pve2" || prev.Found != 4 || prev.Deleted != 0 || !strings.Contains(prev.Categories[3].Note, "nas-nfs") {
		t.Fatalf("preview on pve2: node %s found %d deleted %d: %+v", prev.Node, prev.Found, prev.Deleted, prev.Categories)
	}
	rep, err := e.hub.Cleanup(ctx, "pve2", CleanupSpec{Rules: rules, Trigger: "manual", Auth: token})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 4 || rep.Failed != 0 {
		t.Fatalf("deleted %d, failed %d: %+v", rep.Deleted, rep.Failed, rep.Categories)
	}
	if _, err := os.Stat(filepath.Join(logs, "syslog.3.gz")); err == nil {
		t.Error("old rotated log on pve2 wasn't deleted")
	}
	if _, err := os.Stat(filepath.Join(logs, "syslog")); err != nil {
		t.Error("live log on pve2 was deleted")
	}

	// A node without an agent can't be reached.
	short, c2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer c2()
	if _, err := e.hub.Cleanup(short, "pve9", CleanupSpec{Rules: rules}); err == nil {
		t.Error("cleanup on a node without an agent should fail")
	}
}

func TestHostConfigThroughAgent(t *testing.T) {
	e := newEnv(t)
	_, stop := e.startAgent("pve2")
	defer stop()
	_ = e.cs.Update(func(c *config.Config) error {
		c.HostBackup = config.HostBackup{Enabled: true, TargetID: "t", Keep: 3, EncryptPassphrase: "pw"}
		return nil
	})
	id, err := e.run.StartHostBackup([]string{"pve2"}, token, "manual", "test")
	if err != nil {
		t.Fatal(err)
	}
	run := e.wait(id)
	if run.Status != "ok" || run.Guests[0].Key == "" {
		full, _ := e.run.Get(id)
		t.Fatalf("status %s: %+v\n%s", run.Status, run.Guests[0], strings.Join(full.Log, "\n"))
	}
	if !strings.HasPrefix(run.Guests[0].Key, "hosts/pve2/pylon-host-pve2-") {
		t.Fatalf("key %s", run.Guests[0].Key)
	}
}
