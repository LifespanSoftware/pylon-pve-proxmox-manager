package s3store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

func TestFolderTarget(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := New(config.Target{Kind: config.TargetFolder, Path: dir, Prefix: "pylon"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Test(ctx); err != nil {
		t.Fatalf("test: %v", err)
	}
	key := ArchiveKey("pve1", "qemu", 101, time.Date(2026, 12, 1, 2, 30, 0, 0, time.UTC), "vma.zst", true)
	n, err := st.Upload(ctx, key, strings.NewReader("archive bytes"))
	if err != nil || n != 13 {
		t.Fatalf("upload: %d %v", n, err)
	}
	if err := st.PutManifest(ctx, Manifest{Key: key, Size: n, GuestName: "web"}); err != nil {
		t.Fatal(err)
	}
	// Same layout as a bucket, under the prefix.
	if _, err := os.Stat(filepath.Join(dir, "pylon", "pve1", "qemu", "101")); err != nil {
		t.Fatalf("layout: %v", err)
	}
	list, err := st.List(ctx, "")
	if err != nil || len(list) != 1 || list[0].VMID != 101 || list[0].Size != 13 || !list[0].Encrypted {
		t.Fatalf("list: %+v %v", list, err)
	}
	if l, _ := st.List(ctx, "pve2"); len(l) != 0 {
		t.Fatalf("other node: %+v", l)
	}
	m, err := st.GetManifest(ctx, key)
	if err != nil || m.GuestName != "web" {
		t.Fatalf("manifest: %+v %v", m, err)
	}
	rc, size, err := st.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "archive bytes" || size != 13 {
		t.Fatalf("open: %q %d", b, size)
	}
	if ok, _ := st.Exists(ctx, key); !ok {
		t.Fatal("exists")
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.Exists(ctx, key); ok {
		t.Fatal("still there after delete")
	}
	// Empty guest folders are tidied, the target's own folder is kept.
	if _, err := os.Stat(filepath.Join(dir, "pylon", "pve1")); !os.IsNotExist(err) {
		t.Fatalf("empty folders left: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

func TestFolderTargetRefusesMissingFolderAndEscapes(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "unplugged-disk")
	st, err := New(config.Target{Kind: config.TargetFolder, Path: missing})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Test(ctx); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Fatalf("missing folder: %v", err)
	}
	if _, err := st.Upload(ctx, "pve1/qemu/1/x", strings.NewReader("x")); err == nil {
		t.Fatal("wrote into a missing folder")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("created the missing folder")
	}
	if _, err := New(config.Target{Kind: config.TargetFolder, Path: "relative/dir"}); err == nil {
		t.Fatal("relative path accepted")
	}
	st, _ = New(config.Target{Kind: config.TargetFolder, Path: t.TempDir()})
	if _, err := st.Upload(ctx, "../../etc/evil", strings.NewReader("x")); err == nil {
		t.Fatal("escaped the folder")
	}
}

func TestSMBTargetMountsOnce(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	old := MountSMB
	MountSMB = func(_ context.Context, tg config.Target) (string, error) {
		calls++
		if tg.Share != "//nas/backups" || tg.AccessKey != "pylon" || tg.SecretKey != "pw" {
			t.Errorf("mount got %+v", tg)
		}
		return dir, nil
	}
	defer func() { MountSMB = old }()
	st, err := New(config.Target{Kind: config.TargetSMB, Share: "//nas/backups", AccessKey: "pylon", SecretKey: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Test(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("mount calls: %d", calls)
	}
}

func TestNormalizeShare(t *testing.T) {
	for in, want := range map[string]string{
		`\\nas\backups`:        "//nas/backups",
		"smb://nas/backups/":   "//nas/backups",
		"//10.0.0.5/pve/pylon": "//10.0.0.5/pve/pylon",
		"nas/backups":          "//nas/backups",
	} {
		if got := NormalizeShare(in); got != want || !ValidShare(got) {
			t.Errorf("%q → %q (valid %v), want %q", in, got, ValidShare(got), want)
		}
	}
	if ValidShare("//nas") {
		t.Error("server alone accepted as a share")
	}
}
