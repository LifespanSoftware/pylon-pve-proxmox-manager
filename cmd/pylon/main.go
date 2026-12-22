// Pylon: a modern web UI for Proxmox VE with a built-in S3 backup client.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pylon-ve/pylon"
	"github.com/pylon-ve/pylon/internal/agent"
	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
	"github.com/pylon-ve/pylon/internal/server"
	"github.com/pylon-ve/pylon/internal/updates"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "fake-vzdump" {
		os.Exit(demo.FakeVzdump(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "version" {
		// --schema: the newest config layout this build reads (pylon-update
		// keeps it with each version it keeps, to refuse going back too far).
		if len(os.Args) > 2 && os.Args[2] == "--schema" {
			fmt.Println(config.Schema)
			return
		}
		fmt.Println("pylon", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "config-needs" {
		// The oldest config layout a Pylon must read to use this data dir.
		dir := "/var/lib/pylon"
		if len(os.Args) > 2 {
			dir = os.Args[2]
		}
		n, why, err := config.NeedsFile(filepath.Join(dir, "config.json"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(n, why)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "agent" {
		os.Exit(agentCommand(os.Args[2:]))
	}

	dataDir := flag.String("data", "/var/lib/pylon", "data directory (config, run history)")
	listen := flag.String("listen", "", "listen address (default from config, :8443)")
	cert := flag.String("tls-cert", "", "TLS certificate (default: the node's /etc/pve/local/pve-ssl.pem when present)")
	key := flag.String("tls-key", "", "TLS key (default: /etc/pve/local/pve-ssl.key)")
	insecureHTTP := flag.Bool("http", false, "serve plain HTTP (only behind a TLS proxy or for testing)")
	demoMode := flag.Bool("demo", false, "run against a simulated cluster and in-memory S3 (login root / demo)")
	flag.Parse()
	backup.Version = version

	// A paired node runs as an agent: no UI, it takes work from its hub.
	if !*demoMode {
		if acfg, err := agent.LoadConfig(*dataDir); err == nil {
			runAgent(*dataDir, acfg)
			return
		}
	}

	if *demoMode {
		if *dataDir == "/var/lib/pylon" {
			*dataDir = filepath.Join(os.TempDir(), "pylon-demo")
		}
		*insecureHTTP = true
	}
	server.CaptureLog(os.Stderr) // the connector's server_log
	cfgStore, err := config.Open(filepath.Join(*dataDir, "config.json"))
	if err != nil {
		log.Fatal(err)
	}

	srvDemo := false
	if *demoMode {
		srvDemo = true
		if err := setupDemo(cfgStore, *dataDir); err != nil {
			log.Fatal(err)
		}
	}

	cfg := cfgStore.Get()
	client := pve.New(cfg.PVE.URL, cfg.PVE.InsecureTLS)
	runner := backup.NewRunner(cfgStore, client, *dataDir)
	hub := agent.NewHub(*dataDir)
	runner.Remote = hub.Executor
	sched := backup.NewScheduler(runner)
	srv := server.New(cfgStore, client, runner, sched)
	srv.Demo = srvDemo
	srv.Hub = hub
	srv.Updates = updates.NewChecker()
	srv.Changelog = pylon.Changelog
	if !*demoMode {
		srv.Systemd = updates.NewSystemd()
	}
	paths := cleanup.DefaultPaths()
	if *demoMode {
		paths = demo.SeedHost(filepath.Join(*dataDir, "demo-host"), "pve1")
		runner.Local.HostRoot = filepath.Join(*dataDir, "demo-host")
	}
	srv.Cleaner = &cleanup.Cleaner{Paths: paths, PVE: client, Node: func() string { return cfgStore.Get().PVE.Node }}
	srv.StartCleanupLoop(context.Background())
	srv.StartAlerts(context.Background())
	srv.StartChecklist(context.Background())

	addr := cfg.Listen
	if *listen != "" {
		addr = *listen
	}
	hs := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}

	if *insecureHTTP {
		log.Printf("Pylon %s on http://%s (PVE %s, node %s)", version, addr, cfg.PVE.URL, cfg.PVE.Node)
		if *demoMode {
			log.Printf("demo mode: log in as root / demo")
			go demoAgent(hub, cfgStore, client, *dataDir, addr)
		}
		log.Fatal(hs.ListenAndServe())
	}
	if *cert == "" {
		*cert, *key = "/etc/pve/local/pve-ssl.pem", "/etc/pve/local/pve-ssl.key"
	}
	hs.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if fp, err := certFingerprint(*cert); err == nil {
		srv.Fingerprint = fp
	} else {
		log.Printf("can't read the certificate's fingerprint for agent pairing: %v", err)
	}
	log.Printf("Pylon %s on https://%s (PVE %s, node %s)", version, addr, cfg.PVE.URL, cfg.PVE.Node)
	log.Fatal(hs.ListenAndServeTLS(*cert, *key))
}

// demoPVE is the demo's simulated cluster (the demo agent talks to it as pve2).
var demoPVE *demo.PVE

func setupDemo(cs *config.Store, dataDir string) error {
	demoPVE = demo.NewPVE()
	demoPVE.FilesDir = filepath.Join(dataDir, "demo-storage")
	demo.SeedFiles(demoPVE.FilesDir)
	pveURL := demoPVE.Start()
	s3addr, err := demo.StartS3("pylon-backups")
	if err != nil {
		return err
	}
	// SMB targets get a plain folder instead of a real mount, one per share.
	s3store.MountSMB = func(_ context.Context, t config.Target) (string, error) {
		name := strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(strings.Trim(s3store.NormalizeShare(t.Share), "/"))
		dir := filepath.Join(dataDir, "demo-smb", name)
		return dir, os.MkdirAll(dir, 0o750)
	}
	self, _ := os.Executable()
	return cs.Update(func(c *config.Config) error {
		c.Listen = ":8080"
		c.PVE = config.PVE{URL: pveURL, Node: "pve1", DumpDir: filepath.Join(dataDir, "dump"), DumpStorage: "local",
			VzdumpPath: self + " fake-vzdump", APIToken: "root@pam!pylon=demo-token"}
		// The in-memory S3 gets a new port every start; keep one demo target pointing at it.
		t := config.Target{ID: "demo", Name: "Demo S3 (in-memory)", Endpoint: s3addr, Bucket: "pylon-backups",
			Prefix: "homelab", AccessKey: "demo", SecretKey: "demo", PathStyle: true, Region: "us-east-1"}
		found := false
		for i := range c.Targets {
			if c.Targets[i].ID == "demo" {
				c.Targets[i], found = t, true
			}
		}
		if !found {
			c.Targets = append(c.Targets, t)
		}
		if len(c.Jobs) == 0 {
			c.Jobs = append(c.Jobs, config.Job{ID: "nightly", Name: "Nightly prod", Enabled: true, Schedule: "30 2 * * *",
				TargetID: "demo", VMIDs: []int{100, 101, 103}, Mode: "snapshot", Compress: "zstd",
				Retention: config.Retention{KeepLast: 3, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6}})
		}
		return nil
	})
}
