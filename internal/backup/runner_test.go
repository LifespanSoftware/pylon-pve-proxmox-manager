package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// End to end: fake PVE + fake vzdump + in-memory S3. Backs up two guests with
// passphrase encryption and keep-last=1, runs twice (so one prune happens),
// then restores one backup and checks the wrong passphrase is rejected.
func TestBackupPruneRestore(t *testing.T) {
	dir := t.TempDir()
	vz := filepath.Join(dir, "vzdump")
	// 3 MB of random data, plus a line of progress on stderr like the real tool.
	if err := os.WriteFile(vz, []byte("#!/bin/sh\necho 'INFO: fake vzdump' >&2\nhead -c 3000000 /dev/urandom\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s3addr, err := demo.StartS3("bkt")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	pveURL := demo.NewPVE().Start()
	_ = cs.Update(func(c *config.Config) error {
		c.PVE = config.PVE{URL: pveURL, Node: "pve1", DumpDir: filepath.Join(dir, "dump"), DumpStorage: "local", VzdumpPath: vz}
		c.Targets = []config.Target{{ID: "t", Name: "t", Endpoint: s3addr, Bucket: "bkt", Prefix: "p", AccessKey: "a", SecretKey: "b", PathStyle: true, Region: "us-east-1", PartSizeMB: 5}}
		c.Jobs = []config.Job{{ID: "j", Name: "j", TargetID: "t", VMIDs: []int{100, 103}, Mode: "snapshot", Compress: "zstd",
			EncryptPassphrase: "s3cret", Retention: config.Retention{KeepLast: 1}}}
		return nil
	})
	r := NewRunner(cs, pve.New(pveURL, false), dir)
	auth := pve.Auth{APIToken: "root@pam!t=x"}
	job, _ := cs.Get().Job("j")

	wait := func(id string) *Run {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if run, _ := r.Get(id); run.Status != "running" {
				return run
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("run did not finish")
		return nil
	}

	var last *Run
	for i := 0; i < 2; i++ {
		id, err := r.StartJob(job, auth, "manual", "test")
		if err != nil {
			t.Fatal(err)
		}
		last = wait(id)
		if last.Status != "ok" {
			t.Fatalf("run %d: %s\n%v", i, last.Status, last.Log)
		}
		time.Sleep(1100 * time.Millisecond) // keys have one-second resolution
	}
	for _, g := range last.Guests {
		if g.Pruned != 1 {
			t.Errorf("guest %d pruned %d, want 1", g.VMID, g.Pruned)
		}
	}
	tgt, _ := cs.Get().Target("t")
	st, _ := s3store.New(tgt)
	list, err := st.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("bucket has %d archives, want 2 (one per guest)", len(list))
	}
	for _, b := range list {
		if !b.Encrypted || b.Size < 3_000_000 {
			t.Errorf("archive %s: encrypted=%v size=%d", b.Key, b.Encrypted, b.Size)
		}
		m, err := st.GetManifest(t.Context(), b.Key)
		if err != nil || m.Encryption != "age-scrypt" || len(m.SHA256) != 64 {
			t.Errorf("manifest for %s: %+v %v", b.Key, m, err)
		}
	}

	var key string
	for _, b := range list {
		if b.VMID == 100 {
			key = b.Key
		}
	}
	bad, err := r.StartRestore(RestoreOptions{TargetID: "t", Key: key, VMID: 555, Passphrase: "nope"}, auth, "test")
	if err != nil {
		t.Fatal(err)
	}
	if run := wait(bad); run.Status != "error" {
		t.Fatalf("restore with wrong passphrase: %s", run.Status)
	}
	exists, _ := r.StartRestore(RestoreOptions{TargetID: "t", Key: key, Passphrase: "s3cret"}, auth, "test")
	if run := wait(exists); run.Status != "error" {
		t.Fatal("restoring over an existing VMID without force must fail")
	}
	good, _ := r.StartRestore(RestoreOptions{TargetID: "t", Key: key, VMID: 556, Passphrase: "s3cret"}, auth, "test")
	if run := wait(good); run.Status != "ok" {
		t.Fatalf("restore: %s %v", run.Status, run.Log)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "dump")); len(left) != 0 {
		t.Errorf("staging dir not cleaned: %v", left)
	}
}
