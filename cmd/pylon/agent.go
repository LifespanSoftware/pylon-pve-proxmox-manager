package main

import (
	"context"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pylon-ve/pylon/internal/agent"
	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

const agentUsage = `Usage:
  pylon agent pair <hub-url> <code> [--fingerprint AB:CD:…] [--node NAME]
      Pair this node with a Pylon hub. Get the command, with the code and
      fingerprint filled in, from the hub: System → Nodes → Add agent.
  pylon agent status     Show this node's pairing.
  pylon agent unpair     Forget the hub; Pylon starts as a normal hub again.

Options (all commands):
  --data DIR             Pylon's data directory (default /var/lib/pylon)
`

func agentCommand(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, agentUsage)
		return 2
	}
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	dataDir := fs.String("data", "/var/lib/pylon", "data directory")
	fp := fs.String("fingerprint", "", "SHA-256 fingerprint of the hub's certificate")
	host, _ := os.Hostname()
	node := fs.String("node", strings.Split(host, ".")[0], "this node's name in Proxmox")
	cmd := args[0]
	// Flags may come before or after the positional arguments.
	var pos []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	switch cmd {
	case "pair":
		if len(pos) != 2 {
			fmt.Fprint(os.Stderr, agentUsage)
			return 2
		}
		if strings.HasPrefix(pos[0], "http://") {
			fmt.Fprintln(os.Stderr, "warning: the hub address is plain http, so S3 keys sent to this agent aren't encrypted in transit")
		}
		if strings.HasPrefix(pos[0], "https://") && *fp == "" {
			fmt.Fprintln(os.Stderr, "no --fingerprint given: the hub's certificate must be trusted by this system (e.g. a public certificate on a proxy)")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c, err := agent.Pair(ctx, pos[0], pos[1], *fp, *node, version)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pairing failed:", err)
			return 1
		}
		if err := agent.SaveConfig(*dataDir, c); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("Paired node %s with %s.\nRestart Pylon to start the agent:\n  systemctl restart pylon\n", c.Node, c.Hub)
		return 0
	case "status":
		c, err := agent.LoadConfig(*dataDir)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Println("Not paired: Pylon runs as a hub on this node.")
			return 0
		} else if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		pin := "system CAs"
		if c.Fingerprint != "" {
			pin = "pinned certificate " + c.Fingerprint
		}
		fmt.Printf("Agent for node %s\nHub: %s (%s)\nPaired: %s\nAgent id: %s\n", c.Node, c.Hub, pin, c.PairedAt.Format(time.RFC1123), c.ID)
		return 0
	case "unpair":
		if err := os.Remove(agent.ConfigPath(*dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Unpaired. Remove the agent in the hub too (System → Nodes), then: systemctl restart pylon")
		return 0
	}
	fmt.Fprint(os.Stderr, agentUsage)
	return 2
}

// runAgent is Pylon on a paired node: no UI, it runs what the hub sends.
func runAgent(dataDir string, acfg agent.Config) {
	cs, err := config.Open(filepath.Join(dataDir, "config.json"))
	if err != nil {
		log.Fatal(err)
	}
	pc := cs.Get().PVE
	pc.Node = acfg.Node
	client := pve.New(pc.URL, pc.InsecureTLS)
	ex := &backup.LocalExecutor{PVE: client, DataDir: dataDir, Conf: func() config.PVE { return pc }}
	ex.CleanupLeftovers()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cl := &cleanup.Cleaner{Paths: cleanup.DefaultPaths(), PVE: client, Node: func() string { return pc.Node }, SkipShared: true}
	a := &agent.Agent{Cfg: acfg, Exec: ex, Cleaner: cl, Version: version, StatusFile: filepath.Join(dataDir, "agent-status.json")}
	if err := a.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatalf("agent stopped: %v", err)
	}
}

// certFingerprint reads the first certificate of a PEM file.
func certFingerprint(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			return "", errors.New("no certificate in " + path)
		}
		if blk.Type == "CERTIFICATE" {
			return agent.CertFingerprint(blk.Bytes), nil
		}
	}
}

// demoAgent pairs and runs an in-process agent for the demo's second node,
// so multi-node backups can be tried without a cluster.
func demoAgent(hub *agent.Hub, cs *config.Store, client *pve.Client, dataDir, addr string) {
	_, port, _ := net.SplitHostPort(addr)
	hubURL := "http://127.0.0.1:" + port
	time.Sleep(500 * time.Millisecond) // let the server start
	code, _ := hub.NewCode("demo")
	acfg, err := agent.Pair(context.Background(), hubURL, code, "", "pve2", version)
	if err != nil {
		log.Printf("demo agent: %v", err)
		return
	}
	dir := filepath.Join(dataDir, "agent-pve2")
	_ = os.MkdirAll(dir, 0o711)
	pc := cs.Get().PVE
	pc.Node, pc.DumpDir = "pve2", filepath.Join(dir, "dump")
	client = pve.New(demoPVE.StartAs("pve2"), false) // pve2's own API, as on a real node
	ex := &backup.LocalExecutor{PVE: client, DataDir: dir, Conf: func() config.PVE { return pc }, HostRoot: filepath.Join(dir, "demo-host")}
	log.Printf("demo mode: an agent for pve2 is paired and running")
	cl := &cleanup.Cleaner{Paths: demo.SeedHost(filepath.Join(dir, "demo-host"), "pve2"), PVE: client, Node: func() string { return "pve2" }, SkipShared: true}
	if err := (&agent.Agent{Cfg: acfg, Exec: ex, Cleaner: cl, Version: version}).Run(context.Background()); err != nil {
		log.Printf("demo agent for pve2 stopped: %v", err)
	}
}
