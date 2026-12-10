package errlog

import (
	"testing"
	"time"
)

func TestGroupsByFingerprint(t *testing.T) {
	l := Open("")
	a := l.Record(Entry{Source: Job, Where: "backup: Nightly", Message: "guest 101: vzdump exited 255 after 12s"})
	b := l.Record(Entry{Source: Job, Where: "backup: Nightly", Message: "guest 102: vzdump exited 255 after 40s"})
	if a != b {
		t.Fatal("same error with different numbers made two groups")
	}
	c := l.Record(Entry{Source: Job, Where: "backup: Nightly", Message: "bucket not found"})
	if c == a {
		t.Fatal("different errors share a group")
	}
	g, _ := l.Get(a)
	if g.Count != 2 || len(g.Samples) != 2 || g.FirstSeen.After(g.LastSeen) || g.Message != "guest 102: vzdump exited 255 after 40s" {
		t.Fatalf("group: %+v", g)
	}
	// Browser stacks from two builds (new asset hashes, moved lines) stay one group.
	s1 := "TypeError: x is undefined\n    at Jobs (https://pve:8443/assets/index-AbC123xy.js:12:3456)"
	s2 := "TypeError: x is undefined\n    at Jobs (https://pve:8443/assets/index-Zz99Qq77.js:14:99)"
	if l.Record(Entry{Source: Browser, Message: "x is undefined", Stack: s1}) != l.Record(Entry{Source: Browser, Message: "x is undefined", Stack: s2}) {
		t.Fatal("a new build split a browser error")
	}
	if open, _ := l.Counts(); open != 3 {
		t.Fatalf("open: %d", open)
	}
}

func TestResolveAndReopen(t *testing.T) {
	l := Open("")
	var notified []bool
	l.OnNew = func(_ Group, reopened bool) { notified = append(notified, reopened) }
	id := l.Record(Entry{Source: Server, Where: "GET /api/x", Message: "boom"})
	if n := l.Resolve([]string{id}, true, "root@pam"); n != 1 {
		t.Fatalf("resolved %d", n)
	}
	if g, _ := l.Get(id); !g.Resolved || g.ResolvedBy != "root@pam" {
		t.Fatalf("not resolved: %+v", g)
	}
	if list := l.List(Filter{}, 0); len(list) != 0 {
		t.Fatalf("resolved error still listed as open: %+v", list)
	}
	l.Record(Entry{Source: Server, Where: "GET /api/x", Message: "boom"})
	g, _ := l.Get(id)
	if g.Resolved || g.Reopened != 1 || g.ReopenedAt == nil || g.Count != 2 {
		t.Fatalf("didn't reopen: %+v", g)
	}
	if len(notified) != 2 || notified[0] || !notified[1] {
		t.Fatalf("notifications: %v", notified)
	}
	if _, reopened := l.Counts(); reopened != 1 {
		t.Fatal("reopened count")
	}
}

func TestPersistsAndTrims(t *testing.T) {
	dir := t.TempDir()
	l := Open(dir)
	id := l.Record(Entry{Source: Job, Message: "kept"})
	old := l.Record(Entry{Source: Job, Message: "old and resolved"})
	l.Resolve([]string{old}, true, "x")
	l.mu.Lock()
	past := time.Now().Add(-100 * 24 * time.Hour)
	l.groups[old].ResolvedAt = &past
	l.mu.Unlock()
	l.Record(Entry{Source: Job, Message: "another"}) // trims
	l.Flush()
	l2 := Open(dir)
	if _, ok := l2.Get(id); !ok {
		t.Fatal("not saved")
	}
	if _, ok := l2.Get(old); ok {
		t.Fatal("old resolved group kept")
	}
}
