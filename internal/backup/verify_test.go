package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/demo"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

type nopEvents struct{}

func (nopEvents) Logf(string, ...any) {}
func (nopEvents) AddBytes(int64)      {}

func testStore(t *testing.T) (*s3store.Store, config.Target) {
	t.Helper()
	addr, err := demo.StartS3("bkt")
	if err != nil {
		t.Fatal(err)
	}
	tg := config.Target{ID: "t", Name: "t", Endpoint: addr, Bucket: "bkt", Prefix: "p", AccessKey: "a", SecretKey: "b", PathStyle: true, Region: "us-east-1", PartSizeMB: 5}
	st, err := s3store.New(tg)
	if err != nil {
		t.Fatal(err)
	}
	return st, tg
}

// archive builds an archive as vzdump + Pylon would store it.
func archive(t *testing.T, typ, compress string, size int, rc age.Recipient) []byte {
	t.Helper()
	var raw bytes.Buffer
	if typ == "lxc" {
		_ = demo.WriteTar(&raw, size, nil)
	} else {
		_ = demo.WriteVMA(&raw, size, nil)
	}
	var out bytes.Buffer
	var w io.Writer = &out
	var enc io.WriteCloser
	if rc != nil {
		enc, _ = age.Encrypt(&out, rc)
		w = enc
	}
	switch compress {
	case "zstd":
		zw, _ := zstd.NewWriter(w)
		_, _ = zw.Write(raw.Bytes())
		_ = zw.Close()
	case "gzip":
		gw := gzip.NewWriter(w)
		_, _ = gw.Write(raw.Bytes())
		_ = gw.Close()
	default:
		_, _ = w.Write(raw.Bytes())
	}
	if enc != nil {
		_ = enc.Close()
	}
	return out.Bytes()
}

// put uploads data under key with a manifest describing manifestOf.
func put(t *testing.T, st *s3store.Store, key string, data, manifestOf []byte) {
	t.Helper()
	if _, err := st.Upload(context.Background(), key, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(manifestOf)
	_ = st.PutManifest(context.Background(), s3store.Manifest{Key: key, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(manifestOf)), Created: time.Now()})
}

func TestVerifyArchive(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	now := time.Now()
	key := func(typ string, vmid int, format string, enc bool) string {
		return s3store.ArchiveKey("pve1", typ, vmid, now, format, enc)
	}
	pass, _ := age.NewScryptRecipient("pw")
	id, _ := age.GenerateX25519Identity()

	cases := []struct {
		name, key string
		data      []byte
		vk        VerifyKey
		status    string
		want      string
	}{
		{"VM, zstd", key("qemu", 100, "vma.zst", false), archive(t, "qemu", "zstd", 3<<20, nil), VerifyKey{}, VerifyOK, "VMA reads through"},
		{"container, gzip, passphrase", key("lxc", 103, "tar.gz", true), archive(t, "lxc", "gzip", 2<<20, pass), VerifyKey{Passphrase: "pw"}, VerifyOK, "decrypts; gzip decompresses; tar reads through"},
		{"public key, no private key", key("qemu", 101, "vma.zst", true), archive(t, "qemu", "zstd", 1<<20, id.Recipient()), VerifyKey{}, VerifyPartial, "needs the private key"},
		{"public key, private key given", key("qemu", 102, "vma.zst", true), archive(t, "qemu", "zstd", 1<<20, id.Recipient()), VerifyKey{Identity: id.String()}, VerifyOK, "decrypts"},
		{"wrong passphrase", key("lxc", 104, "tar.zst", true), archive(t, "lxc", "zstd", 1<<20, pass), VerifyKey{Passphrase: "nope"}, VerifyFailed, "can't decrypt"},
		{"garbage", key("qemu", 105, "vma.zst", false), bytes.Repeat([]byte("not zstd"), 1000), VerifyKey{}, VerifyFailed, ""},
		{"uncompressed VMA", key("qemu", 106, "vma", false), archive(t, "qemu", "", 1<<20, nil), VerifyKey{}, VerifyOK, "VMA reads through"},
	}
	for _, c := range cases {
		put(t, st, c.key, c.data, c.data)
		got := VerifyArchive(ctx, st, c.key, c.vk, nopEvents{})
		if got.Status != c.status || !strings.Contains(got.Detail+got.Error, c.want) {
			t.Errorf("%s: %s %q %q", c.name, got.Status, got.Detail, got.Error)
		}
	}

	// Bit rot: the stored bytes differ from what was uploaded.
	good := archive(t, "qemu", "", 1<<20, nil)
	bad := append([]byte(nil), good...)
	bad[len(bad)/2] ^= 0xff
	k := key("qemu", 200, "vma", false)
	put(t, st, k, bad, good)
	if got := VerifyArchive(ctx, st, k, VerifyKey{}, nopEvents{}); got.Status != VerifyFailed || !strings.Contains(got.Error, "SHA-256 doesn't match") {
		t.Errorf("bit rot: %s %q", got.Status, got.Error)
	}
	// Truncated upload, recorded as such in the manifest: the structure check catches it.
	short := good[:len(good)-1000]
	k = key("qemu", 201, "vma", false)
	put(t, st, k, short, short)
	if got := VerifyArchive(ctx, st, k, VerifyKey{}, nopEvents{}); got.Status != VerifyFailed || !strings.Contains(got.Error, "cut short") {
		t.Errorf("truncated: %s %q", got.Status, got.Error)
	}
	// Truncated after upload (manifest has the full size).
	k = key("qemu", 202, "vma", false)
	put(t, st, k, short, good)
	if got := VerifyArchive(ctx, st, k, VerifyKey{}, nopEvents{}); got.Status != VerifyFailed {
		t.Errorf("truncated in bucket: %s %q", got.Status, got.Error)
	}
	// lzo can't be unpacked: checksum only.
	k = key("qemu", 203, "vma.lzo", false)
	put(t, st, k, []byte("lzo data"), []byte("lzo data"))
	if got := VerifyArchive(ctx, st, k, VerifyKey{}, nopEvents{}); got.Status != VerifyPartial || !strings.Contains(got.Detail, "checksum matches") {
		t.Errorf("lzo: %s %q %q", got.Status, got.Detail, got.Error)
	}
}

// A job with "check after upload", then a manual check after the archive
// is damaged in the bucket.
func TestVerifyAfterBackupAndManualCheck(t *testing.T) {
	dir := t.TempDir()
	vmaFile := filepath.Join(dir, "disk.vma.zst")
	_ = os.WriteFile(vmaFile, archive(t, "qemu", "zstd", 2<<20, nil), 0o644)
	vz := filepath.Join(dir, "vzdump")
	_ = os.WriteFile(vz, []byte("#!/bin/sh\necho 'INFO: fake' >&2\ncat "+vmaFile+"\n"), 0o755)
	st, tg := testStore(t)
	cs, _ := config.Open(filepath.Join(dir, "config.json"))
	pveURL := demo.NewPVE().Start()
	_ = cs.Update(func(c *config.Config) error {
		c.PVE = config.PVE{URL: pveURL, Node: "pve1", VzdumpPath: vz}
		c.Targets = []config.Target{tg}
		return nil
	})
	r := NewRunner(cs, pve.New(pveURL, false), dir)
	job := config.Job{ID: "j", Name: "j", TargetID: "t", VMIDs: []int{100}, Compress: "zstd", EncryptPassphrase: "pw", VerifyAfter: true,
		Retention: config.Retention{KeepLast: 1}}
	wait := func(id string) *Run {
		for i := 0; i < 600; i++ {
			if run, _ := r.Get(id); run.Status != "running" {
				return run
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("run didn't finish")
		return nil
	}
	id, _ := r.StartJob(job, pve.Auth{APIToken: "root@pam!t=x"}, "manual", "")
	run := wait(id)
	g := run.Guests[0]
	if run.Status != "ok" || g.Check != VerifyOK || !strings.Contains(g.Note, "decrypts") || g.Bytes < 1000 {
		t.Fatalf("backup with check: %s %+v\n%s", run.Status, g, strings.Join(run.Log, "\n"))
	}
	if v := r.Verified("t")[g.Key]; v.Status != VerifyOK {
		t.Errorf("remembered: %+v", v)
	}

	// Damage it in the bucket, then check by hand.
	_, _ = st.Upload(context.Background(), g.Key, bytes.NewReader([]byte("overwritten")))
	vid, err := r.StartVerify("t", []string{g.Key}, VerifyKey{Passphrase: "pw"}, "manual", "alice")
	if err != nil {
		t.Fatal(err)
	}
	vr := wait(vid)
	if vr.Kind != "verify" || vr.Status != "error" || !strings.Contains(vr.Guests[0].Error, "check failed") {
		t.Fatalf("manual check: %s %+v", vr.Status, vr.Guests[0])
	}
	if v := r.Verified("t")[g.Key]; v.Status != VerifyFailed {
		t.Errorf("remembered failure: %+v", v)
	}
	// Results survive a restart.
	if v := NewRunner(cs, pve.New(pveURL, false), dir).Verified("t")[g.Key]; v.Status != VerifyFailed {
		t.Errorf("after restart: %+v", v)
	}
}
