package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
)

// newFilesEnv: a single Pylon on pve1 (no agent on pve2), with the demo's
// ISO and template folders: pve1 and the shared NAS have ISOs, pve2 only a
// template.
func newFilesEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	fake := demo.NewPVE()
	fake.FilesDir = filepath.Join(dir, "storage")
	demo.SeedFiles(fake.FilesDir)
	s3addr, err := demo.StartS3("bkt")
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.PVE.Node = "pve1"
		c.Targets = []config.Target{{ID: "t", Name: "t", Endpoint: s3addr, Bucket: "bkt", AccessKey: "a", SecretKey: "b", PathStyle: true, Region: "us-east-1"}}
		return nil
	})
	e := &testEnv{t: t, dir: dir, cfg: cfg, client: pve.New(fake.Start(), false), host: "10.0.0.11:8443"}
	e.restart()
	return e, fake.FilesDir
}

func TestShareLibraryPlan(t *testing.T) {
	e, _ := newFilesEnv(t)
	c := e.login("root@pam")
	w := e.do("POST", "/api/library/share", c, map[string]any{"targetId": "t", "dryRun": true, "items": []backup.LibraryItem{
		{Kind: "iso", Name: "ubuntu-24.04.3-live-server-amd64.iso"},       // only on pve1's local
		{Kind: "iso", Name: "Win11_24H2_English_x64.iso"},                 // already on the shared NAS
		{Kind: "vztmpl", Name: "debian-13-standard_13.1-2_amd64.tar.zst"}, // pve1 only; the NAS doesn't take templates
	}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		Plan    []sharePlan `json:"plan"`
		Skipped []shareSkip `json:"skipped"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	// One copy of the Ubuntu ISO on the shared NAS, for pve2, sent by pve1's Pylon.
	if len(out.Plan) != 1 || out.Plan[0].Storage != "nas-nfs" || !out.Plan[0].Shared || out.Plan[0].Node != "pve1" ||
		len(out.Plan[0].Covers) != 1 || out.Plan[0].Covers[0] != "pve2" || out.Plan[0].RunID != "" {
		t.Fatalf("plan: %+v", out.Plan)
	}
	why := map[string]string{}
	for _, s := range out.Skipped {
		why[s.Name] = s.Why
	}
	if why["Win11_24H2_English_x64.iso"] != "every node can already use it" {
		t.Errorf("Win11: %q", why["Win11_24H2_English_x64.iso"])
	}
	if why["debian-13-standard_13.1-2_amd64.tar.zst"] == "" {
		t.Errorf("the template can't reach pve2 (no shared storage takes templates, no agent), so it should be skipped: %+v", out.Skipped)
	}
}

func TestDedupeLocalCopies(t *testing.T) {
	e, files := newFilesEnv(t)
	c := e.login("root@pam")
	local := filepath.Join(files, "pve1/local/template/iso")

	// Listing only: nothing is deleted.
	w := e.do("POST", "/api/library/dedupe", c, map[string]any{"node": "pve1"})
	var out struct {
		Duplicates []dupe `json:"duplicates"`
		Freed      int64  `json:"freed"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || len(out.Duplicates) != 2 || out.Freed != 0 {
		t.Fatalf("%d %+v", w.Code, out)
	}
	if _, err := os.Stat(filepath.Join(local, "debian-13.2.0-amd64-netinst.iso")); err != nil {
		t.Fatal("listing deleted a file")
	}

	w = e.do("POST", "/api/library/dedupe", c, map[string]any{"node": "pve1", "apply": true})
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out.Freed != 6<<20 {
		t.Fatalf("freed %d: %+v", out.Freed, out.Duplicates)
	}
	if _, err := os.Stat(filepath.Join(local, "debian-13.2.0-amd64-netinst.iso")); err == nil {
		t.Error("the local duplicate of the Debian ISO is still there")
	}
	// VM 105 has the local virtio-win ISO attached: kept.
	if _, err := os.Stat(filepath.Join(local, "virtio-win-0.1.271.iso")); err != nil {
		t.Error("an ISO attached to a VM was deleted")
	}
	for _, d := range out.Duplicates {
		if d.Name == "virtio-win-0.1.271.iso" && d.Used != "VM 105" {
			t.Errorf("virtio-win should be marked as used by VM 105: %+v", d)
		}
	}
	// Files that only exist locally are never touched.
	if _, err := os.Stat(filepath.Join(local, "ubuntu-24.04.3-live-server-amd64.iso")); err != nil {
		t.Error("a file with no shared copy was deleted")
	}
}
