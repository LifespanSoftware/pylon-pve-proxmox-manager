package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

type filesEnv struct {
	t      *testing.T
	r      *Runner
	files  string
	target config.Target
	auth   pve.Auth
}

func newFilesEnv(t *testing.T) *filesEnv {
	t.Helper()
	dir := t.TempDir()
	s3addr, err := demo.StartS3("bkt")
	if err != nil {
		t.Fatal(err)
	}
	fake := demo.NewPVE()
	fake.FilesDir = filepath.Join(dir, "storage")
	demo.SeedFiles(fake.FilesDir)
	pveURL := fake.Start()
	cs, _ := config.Open(filepath.Join(dir, "config.json"))
	tg := config.Target{ID: "t", Name: "t", Endpoint: s3addr, Bucket: "bkt", Prefix: "p", AccessKey: "a", SecretKey: "b", PathStyle: true, Region: "us-east-1", PartSizeMB: 5}
	_ = cs.Update(func(c *config.Config) error {
		c.PVE = config.PVE{URL: pveURL, Node: "pve1", DumpDir: filepath.Join(dir, "dump"), DumpStorage: "local"}
		c.Targets = []config.Target{tg}
		return nil
	})
	r := NewRunner(cs, pve.New(pveURL, false), dir)
	return &filesEnv{t: t, r: r, files: fake.FilesDir, target: tg, auth: pve.Auth{APIToken: "root@pam!t=x"}}
}

func (e *filesEnv) wait(id string) *Run {
	e.t.Helper()
	// Generous: under the race detector on a small self-hosted runner one run can take over 30 s.
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if run, _ := e.r.Get(id); run.Status != "running" {
			return run
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatal("run did not finish")
	return nil
}

func TestLibraryRoundTrip(t *testing.T) {
	e := newFilesEnv(t)
	iso := "debian-13.2.0-amd64-netinst.iso"
	orig, err := os.ReadFile(filepath.Join(e.files, "pve1/local/template/iso", iso))
	if err != nil {
		t.Fatal(err)
	}

	// Upload an ISO and a template from pve1's local storage.
	id, err := e.r.StartLibrary(LibraryRequest{TargetID: "t", Op: "upload", Node: "pve1", Items: []LibraryItem{
		{Kind: "iso", Name: iso, Storage: "local"},
		{Kind: "vztmpl", Name: "debian-13-standard_13.1-2_amd64.tar.zst", Storage: "local"},
	}}, e.auth, "root@pam")
	if err != nil {
		t.Fatal(err)
	}
	if run := e.wait(id); run.Status != "ok" {
		full, _ := e.r.Get(id)
		t.Fatalf("upload: %s\n%s", run.Status, strings.Join(full.Log, "\n"))
	}
	st, _ := s3store.New(e.target)
	list, err := st.ListLibrary(context.Background(), "")
	if err != nil || len(list) != 2 {
		t.Fatalf("library: %v %+v", err, list)
	}
	m, err := st.GetFileManifest(context.Background(), "library/iso/"+iso)
	if err != nil || m.Size != int64(len(orig)) || m.Node != "pve1" || len(m.SHA256) != 64 {
		t.Fatalf("manifest: %v %+v", err, m)
	}

	// Send it to the shared NFS storage (which has an older copy), then check the bytes.
	id, err = e.r.StartLibrary(LibraryRequest{TargetID: "t", Op: "download", Node: "pve1", Storage: "nas-nfs", Overwrite: true,
		Items: []LibraryItem{{Kind: "iso", Name: iso}}}, e.auth, "root@pam")
	if err != nil {
		t.Fatal(err)
	}
	if run := e.wait(id); run.Status != "ok" {
		full, _ := e.r.Get(id)
		t.Fatalf("download: %s\n%s", run.Status, strings.Join(full.Log, "\n"))
	}
	got, err := os.ReadFile(filepath.Join(e.files, "shared/nas-nfs/template/iso", iso))
	if err != nil || !bytes.Equal(got, orig) {
		t.Fatalf("downloaded file differs: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(e.files, "shared/nas-nfs/template/iso/.*")); len(left) != 0 {
		t.Fatalf("partial file left behind: %v", left)
	}

	// A second download doesn't overwrite without asking.
	id, _ = e.r.StartLibrary(LibraryRequest{TargetID: "t", Op: "download", Node: "pve1", Storage: "nas-nfs",
		Items: []LibraryItem{{Kind: "iso", Name: iso}}}, e.auth, "root@pam")
	if run := e.wait(id); run.Status != "error" || !strings.Contains(run.Guests[0].Error, "already") {
		t.Fatalf("expected 'already there': %+v", run.Guests[0])
	}

	// A file that doesn't match its manifest's checksum is never saved.
	if _, err := st.Upload(context.Background(), "library/iso/"+iso, bytes.NewReader([]byte("tampered"))); err != nil {
		t.Fatal(err)
	}
	id, _ = e.r.StartLibrary(LibraryRequest{TargetID: "t", Op: "download", Node: "pve1", Storage: "local", Overwrite: true,
		Items: []LibraryItem{{Kind: "iso", Name: iso}}}, e.auth, "root@pam")
	if run := e.wait(id); run.Status != "error" || !strings.Contains(run.Guests[0].Error, "checksum") {
		t.Fatalf("expected a checksum error: %+v", run.Guests[0])
	}
	if got, _ := os.ReadFile(filepath.Join(e.files, "pve1/local/template/iso", iso)); !bytes.Equal(got, orig) {
		t.Fatal("the local file was replaced by a download that failed its checksum")
	}

	// Names with folders in them are refused.
	if _, err := e.r.StartLibrary(LibraryRequest{TargetID: "t", Op: "upload", Node: "pve1",
		Items: []LibraryItem{{Kind: "iso", Name: "../../etc/shadow", Storage: "local"}}}, e.auth, ""); err == nil {
		t.Fatal("a path in a file name was accepted")
	}
}

func TestHostConfigBackup(t *testing.T) {
	e := newFilesEnv(t)
	root := filepath.Join(t.TempDir(), "host")
	demo.SeedHost(root, "pve1")
	e.r.Local.HostRoot = root
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	// Without a key it refuses: the copy holds secrets.
	_ = e.r.Cfg.Update(func(c *config.Config) error {
		c.HostBackup = config.HostBackup{Enabled: true, TargetID: "t", Keep: 2}
		return nil
	})
	if _, err := e.r.StartHostBackup([]string{"pve1"}, e.auth, "manual", ""); err == nil {
		t.Fatal("an unencrypted host copy was allowed")
	}

	_ = e.r.Cfg.Update(func(c *config.Config) error {
		c.HostBackup.EncryptRecipient = id.Recipient().String()
		c.HostBackup.ExtraPaths = []string{"/opt/scripts"}
		return nil
	})
	_ = os.MkdirAll(filepath.Join(root, "opt/scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "opt/scripts/backup-db.sh"), []byte("#!/bin/sh\n"), 0o755)

	st, _ := s3store.New(e.target)
	for i := 0; i < 3; i++ {
		runID, err := e.r.StartHostBackup([]string{"pve1"}, e.auth, "manual", "root@pam")
		if err != nil {
			t.Fatal(err)
		}
		if run := e.wait(runID); run.Status != "ok" {
			full, _ := e.r.Get(runID)
			t.Fatalf("host backup %d: %s\n%s", i, run.Status, strings.Join(full.Log, "\n"))
		}
		time.Sleep(1100 * time.Millisecond) // keys have one-second resolution
	}
	copies, err := st.ListHosts(context.Background(), "pve1")
	if err != nil || len(copies) != 2 {
		t.Fatalf("keep 2: %v, %d copies", err, len(copies))
	}
	if !copies[0].Encrypted || !strings.HasSuffix(copies[0].Key, ".tar.gz.age") {
		t.Fatalf("copy isn't encrypted: %+v", copies[0])
	}

	// Decrypt and read it back.
	obj, _, err := st.Open(context.Background(), copies[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	dec, err := age.Decrypt(obj, id)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]*tar.Header{}
	content := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			content[h.Name] = string(b)
		}
	}
	for _, want := range []string{"etc/pve/storage.cfg", "etc/pve/priv/authkey.key", "etc/network/interfaces", "etc/hosts",
		"etc/ssh/ssh_host_ed25519_key", "root/.ssh/authorized_keys", "opt/scripts/backup-db.sh", "pylon/RESTORE.md", "pylon/info.json",
		"var/lib/pylon/config.json", "var/lib/pylon/secret.key"} {
		if got[want] == nil {
			t.Errorf("%s missing from the copy", want)
		}
	}
	if h := got["etc/pve/local"]; h == nil || h.Typeflag != tar.TypeSymlink || h.Linkname != "nodes/pve1" {
		t.Errorf("etc/pve/local should be kept as a symlink: %+v", h)
	}
	if !strings.Contains(content["etc/network/interfaces"], "10.0.0.11/24") {
		t.Errorf("interfaces content: %q", content["etc/network/interfaces"])
	}
	if h := got["etc/pve/priv/authkey.key"]; h != nil && h.Mode&0o077 != 0 {
		t.Errorf("secret file mode not kept: %o", h.Mode)
	}
	m, err := st.GetFileManifest(context.Background(), copies[0].Key)
	if err != nil || m.Encryption != "age-x25519" || m.Files < 10 {
		t.Fatalf("manifest: %v %+v", err, m)
	}
}
