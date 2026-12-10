// Package errlog is Pylon's error log: errors from the server, from
// background work and from the browser, grouped by fingerprint so the same
// fault shows once with a count, when it was first and last seen, and its
// stack. An admin marks a group resolved; it reopens by itself if the same
// error happens again.
//
// It lives in errors.json in the data directory (0600) and is kept small:
// at most maxGroups groups, resolved ones dropped after resolvedKeep.
package errlog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sources of errors.
const (
	Server  = "server"  // a request Pylon itself failed (a panic or a 500)
	Job     = "job"     // background work: backups, checks, copies, cleanup, updates
	Browser = "browser" // the web app, reported by the browser
)

const (
	maxGroups    = 500
	maxSamples   = 5
	resolvedKeep = 90 * 24 * time.Hour
	maxMessage   = 2000
	maxStack     = 16 << 10
)

// Sample is one occurrence, kept for the newest few.
type Sample struct {
	Time   time.Time `json:"time"`
	Detail string    `json:"detail,omitempty"` // e.g. the request, the run, the page
	User   string    `json:"user,omitempty"`
}

// Group is every occurrence of one error.
type Group struct {
	ID         string     `json:"id"` // the fingerprint
	Source     string     `json:"source"`
	Where      string     `json:"where,omitempty"` // route, job or page it came from
	Message    string     `json:"message"`
	Stack      string     `json:"stack,omitempty"` // from the newest occurrence
	Count      int        `json:"count"`
	FirstSeen  time.Time  `json:"firstSeen"`
	LastSeen   time.Time  `json:"lastSeen"`
	Resolved   bool       `json:"resolved"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	ResolvedBy string     `json:"resolvedBy,omitempty"`
	// Reopened counts how often it came back after being resolved;
	// ReopenedAt is the latest time.
	Reopened   int        `json:"reopened,omitempty"`
	ReopenedAt *time.Time `json:"reopenedAt,omitempty"`
	Samples    []Sample   `json:"samples,omitempty"`
}

// Entry is one error being reported.
type Entry struct {
	Source  string
	Where   string
	Message string
	Stack   string
	Detail  string
	User    string
	Time    time.Time // zero means now
}

type Log struct {
	mu     sync.Mutex
	saveMu sync.Mutex
	path   string // "" keeps it in memory
	groups map[string]*Group
	dirty  bool
	// OnNew is called (outside the lock) when an error is first seen or
	// reopens, for the audit log or notifications. May be nil.
	OnNew func(g Group, reopened bool)
}

// Open loads errors.json from dataDir ("" for in memory only).
func Open(dataDir string) *Log {
	l := &Log{groups: map[string]*Group{}}
	if dataDir != "" {
		l.path = filepath.Join(dataDir, "errors.json")
		if b, err := os.ReadFile(l.path); err == nil {
			var list []*Group
			if json.Unmarshal(b, &list) == nil {
				for _, g := range list {
					if g != nil && g.ID != "" {
						l.groups[g.ID] = g
					}
				}
			}
		}
		go l.flusher()
	}
	return l
}

var (
	reUUID  = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reHex   = regexp.MustCompile(`\b(0x)?[0-9a-fA-F]{8,}\b`)
	reNum   = regexp.MustCompile(`\d+`)
	reSpace = regexp.MustCompile(`\s+`)
	// Go stack: "\t/path/file.go:123 +0x1f"; browser: "at f (app.js:1:2345)".
	reFrameLine = regexp.MustCompile(`:\d+(:\d+)?`)
	reFrameOff  = regexp.MustCompile(`\+0x[0-9a-f]+`)
	reAsset     = regexp.MustCompile(`assets/([A-Za-z0-9_-]+?)-[A-Za-z0-9_-]{6,}\.js`)
)

// normalize strips what changes between occurrences of the same error:
// ids, numbers, addresses, and line numbers and build hashes in stacks.
func normalize(s string) string {
	s = reUUID.ReplaceAllString(s, "<id>")
	s = reHex.ReplaceAllString(s, "<hex>")
	s = reNum.ReplaceAllString(s, "<n>")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// topFrames is the first few frames of a stack, without line numbers, so a
// new release (moved lines, new asset hashes) doesn't split a group.
func topFrames(stack string) string {
	var out []string
	for _, line := range strings.Split(stack, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "goroutine ") || strings.Contains(line, "runtime/debug.Stack") ||
			strings.Contains(line, "runtime/panic.go") || strings.HasPrefix(line, "panic(") {
			continue
		}
		line = reAsset.ReplaceAllString(line, "assets/$1.js")
		line = reFrameOff.ReplaceAllString(reFrameLine.ReplaceAllString(line, ""), "")
		out = append(out, line)
		if len(out) == 4 {
			break
		}
	}
	return strings.Join(out, "\n")
}

// Fingerprint is the group id for an error.
func Fingerprint(source, where, message, stack string) string {
	h := sha256.Sum256([]byte(source + "\x00" + normalize(where) + "\x00" + normalize(message) + "\x00" + topFrames(stack)))
	return hex.EncodeToString(h[:8])
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Record adds one occurrence and returns its group's id. A resolved group
// reopens.
func (l *Log) Record(e Entry) string {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Time = e.Time.UTC()
	e.Message = clip(strings.TrimSpace(e.Message), maxMessage)
	if e.Message == "" {
		e.Message = "(no message)"
	}
	e.Stack = clip(e.Stack, maxStack)
	id := Fingerprint(e.Source, e.Where, e.Message, e.Stack)

	l.mu.Lock()
	g := l.groups[id]
	isNew, reopened := g == nil, false
	if isNew {
		g = &Group{ID: id, Source: e.Source, Where: e.Where, FirstSeen: e.Time}
		l.groups[id] = g
	}
	g.Count++
	g.Message = e.Message
	if e.Stack != "" {
		g.Stack = e.Stack
	}
	if e.Time.After(g.LastSeen) {
		g.LastSeen = e.Time
	}
	if g.Resolved {
		g.Resolved, g.ResolvedAt, g.ResolvedBy = false, nil, ""
		g.Reopened++
		t := e.Time
		g.ReopenedAt = &t
		reopened = true
	}
	g.Samples = append([]Sample{{Time: e.Time, Detail: clip(e.Detail, 500), User: e.User}}, g.Samples...)
	if len(g.Samples) > maxSamples {
		g.Samples = g.Samples[:maxSamples]
	}
	l.trimLocked()
	l.dirty = true
	snap := *g
	onNew := l.OnNew
	l.mu.Unlock()
	if onNew != nil && (isNew || reopened) {
		onNew(snap, reopened)
	}
	return id
}

// trimLocked drops old resolved groups, then the oldest groups over the cap.
func (l *Log) trimLocked() {
	now := time.Now()
	for id, g := range l.groups {
		if g.Resolved && g.ResolvedAt != nil && now.Sub(*g.ResolvedAt) > resolvedKeep {
			delete(l.groups, id)
		}
	}
	if len(l.groups) <= maxGroups {
		return
	}
	list := l.sortedLocked()
	// Resolved first, then oldest last-seen.
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Resolved != list[j].Resolved {
			return list[i].Resolved
		}
		return list[i].LastSeen.Before(list[j].LastSeen)
	})
	for _, g := range list[:len(list)-maxGroups] {
		delete(l.groups, g.ID)
	}
}

func (l *Log) sortedLocked() []*Group {
	out := make([]*Group, 0, len(l.groups))
	for _, g := range l.groups {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}

// Filter for List.
type Filter struct {
	Status string // "open" (default), "resolved" or "all"
	Source string // "" for every source
	Query  string // words in the message or where
	Since  time.Time
}

// List returns groups, most recently seen first, without samples' stacks
// trimmed (the caller decides what to show).
func (l *Log) List(f Filter, limit int) []Group {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := strings.ToLower(strings.TrimSpace(f.Query))
	out := []Group{}
	for _, g := range l.sortedLocked() {
		switch f.Status {
		case "all":
		case "resolved":
			if !g.Resolved {
				continue
			}
		default:
			if g.Resolved {
				continue
			}
		}
		if f.Source != "" && g.Source != f.Source {
			continue
		}
		if !f.Since.IsZero() && g.LastSeen.Before(f.Since) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(g.Message+" "+g.Where), q) {
			continue
		}
		out = append(out, *g)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Get returns one group.
func (l *Log) Get(id string) (Group, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	g, ok := l.groups[id]
	if !ok {
		return Group{}, false
	}
	return *g, true
}

// Counts returns how many groups are open, and how many of those reopened.
func (l *Log) Counts() (open, reopened int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, g := range l.groups {
		if !g.Resolved {
			open++
			if g.Reopened > 0 {
				reopened++
			}
		}
	}
	return
}

// Resolve marks groups resolved (or open again with resolved=false). It
// returns how many changed.
func (l *Log) Resolve(ids []string, resolved bool, by string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now().UTC()
	n := 0
	for _, id := range ids {
		g, ok := l.groups[id]
		if !ok || g.Resolved == resolved {
			continue
		}
		g.Resolved = resolved
		if resolved {
			t := now
			g.ResolvedAt, g.ResolvedBy = &t, by
		} else {
			g.ResolvedAt, g.ResolvedBy = nil, ""
		}
		n++
	}
	if n > 0 {
		l.dirty = true
	}
	return n
}

// Delete forgets groups entirely.
func (l *Log) Delete(ids []string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, id := range ids {
		if _, ok := l.groups[id]; ok {
			delete(l.groups, id)
			n++
		}
	}
	if n > 0 {
		l.dirty = true
	}
	return n
}

// Flush writes errors.json now if anything changed.
func (l *Log) Flush() {
	if l.path == "" {
		return
	}
	l.mu.Lock()
	if !l.dirty {
		l.mu.Unlock()
		return
	}
	b, err := json.Marshal(l.sortedLocked())
	l.dirty = false
	l.mu.Unlock()
	if err != nil {
		return
	}
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, l.path)
	}
}

// flusher saves changes every few seconds, so a burst of errors is one write.
func (l *Log) flusher() {
	for range time.Tick(3 * time.Second) {
		l.Flush()
	}
}
