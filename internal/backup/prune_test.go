package backup

import (
	"testing"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

func mk(ts ...string) []s3store.Backup {
	var out []s3store.Backup
	for _, s := range ts {
		t, _ := time.Parse("2006-01-02 15:04", s)
		out = append(out, s3store.Backup{Key: s, Time: t})
	}
	return out
}

func keys(bs []s3store.Backup) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Key)
	}
	return out
}

func TestPruneKeepLastAndDaily(t *testing.T) {
	list := mk(
		"2026-11-27 02:00", "2026-11-26 14:00", "2026-11-26 02:00",
		"2026-11-25 02:00", "2026-11-24 02:00", "2026-11-23 02:00",
	)
	keep, remove := Prune(list, config.Retention{KeepLast: 2, KeepDaily: 2}, time.UTC)
	// last 2: 27 02:00, 26 14:00. daily(2): 27 and 26 already covered -> 25, 24.
	want := []string{"2026-11-27 02:00", "2026-11-26 14:00", "2026-11-25 02:00", "2026-11-24 02:00"}
	if got := keys(keep); len(got) != len(want) {
		t.Fatalf("keep = %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("keep = %v, want %v", got, want)
			}
		}
	}
	if len(remove) != 2 {
		t.Fatalf("remove = %v", keys(remove))
	}
}

func TestPruneMonthly(t *testing.T) {
	list := mk("2026-11-27 02:00", "2026-11-01 02:00", "2026-10-15 02:00", "2026-10-01 02:00", "2026-09-30 02:00")
	keep, _ := Prune(list, config.Retention{KeepMonthly: 3}, time.UTC)
	want := []string{"2026-11-27 02:00", "2026-10-15 02:00", "2026-09-30 02:00"}
	got := keys(keep)
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("keep = %v, want %v", got, want)
	}
}

func TestPruneEmptyKeepsAll(t *testing.T) {
	list := mk("2026-11-27 02:00", "2026-11-26 02:00")
	keep, remove := Prune(list, config.Retention{}, time.UTC)
	if len(keep) != 2 || len(remove) != 0 {
		t.Fatal("empty retention must keep everything")
	}
}

func TestArchiveKeyRoundTrip(t *testing.T) {
	ts := time.Date(2026, 11, 27, 2, 30, 0, 0, time.UTC)
	k := s3store.ArchiveKey("pve1", "qemu", 101, ts, "vma.zst", true)
	if k != "pve1/qemu/101/vzdump-qemu-101-2026_11_27-02_30_00.vma.zst.age" {
		t.Fatal(k)
	}
	b, ok := s3store.ParseKey(k)
	if !ok || b.VMID != 101 || b.Node != "pve1" || !b.Encrypted || b.Format != "vma.zst" || !b.Time.Equal(ts) {
		t.Fatalf("%+v %v", b, ok)
	}
	if _, ok := s3store.ParseKey(k + ".manifest.json"); ok {
		t.Fatal("manifest parsed as archive")
	}
}
