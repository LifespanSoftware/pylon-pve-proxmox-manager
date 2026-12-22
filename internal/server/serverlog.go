package server

import (
	"errors"
	"io"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The server log: the last lines Pylon itself printed, kept in memory so the
// connector's server_log can show them without shell access to the node. The
// journal (journalctl -u pylon) stays the full record. Secrets, user names
// and addresses are taken out before a line is kept.

const (
	logKeep    = 2000
	logMaxLine = 4000
)

type logLine struct {
	Time  time.Time `json:"time"`
	Level string    `json:"level"` // error | info
	Text  string    `json:"text"`
}

// LogBuffer is an io.Writer for the standard logger that keeps the newest
// lines. The zero value is ready to use.
type LogBuffer struct {
	mu    sync.Mutex
	lines []logLine // oldest first
}

// ServerLog is what this process has printed. CaptureLog fills it.
var ServerLog = &LogBuffer{}

// CaptureLog makes the standard logger write to w as before and to ServerLog.
func CaptureLog(w io.Writer) { log.SetOutput(io.MultiWriter(w, ServerLog)) }

var (
	logStamp   = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(\.\d+)? `)
	logProblem = regexp.MustCompile(`(?i)\b(panic|fatal|errors?|failed|can't|couldn't|cannot|refused|timed out)\b`)
	logMasks   = []struct {
		re *regexp.Regexp
		to string
	}{
		{regexp.MustCompile(`(?i)(PVEAPIToken=)\S+`), "$1[hidden]"},
		{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 [hidden]"},
		{regexp.MustCompile(`(?i)\b(pass(?:word|phrase)?|secret|token|ticket|cookie|api[-_]?key|secret[-_]?key|access[-_]?key|authorization)(["']?\s*[=:]\s*["']?)[^\s"',;&]+`), "$1$2[hidden]"},
		{regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`), "$1[hidden]@"},
		// user@realm (a Proxmox account) and email addresses.
		{regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9][A-Za-z0-9.-]*(![A-Za-z0-9._-]+)?`), "[user]"},
		// Where someone connected from.
		{regexp.MustCompile(`\bfrom (\[[0-9A-Fa-f:.%a-z]+\]|\d{1,3}(?:\.\d{1,3}){3}|[0-9A-Fa-f]*:[0-9A-Fa-f:.]+)(:\d+)?`), "from [address]"},
	}
)

func maskLog(s string) string {
	for _, m := range logMasks {
		s = m.re.ReplaceAllString(s, m.to)
	}
	return s
}

// Write keeps one log call as one entry, however many lines it has (a panic
// comes with its stack).
func (b *LogBuffer) Write(p []byte) (int, error) {
	text := strings.TrimRight(logStamp.ReplaceAllString(string(p), ""), "\n")
	if text == "" {
		return len(p), nil
	}
	text = clipText(maskLog(text), logMaxLine)
	level := "info"
	if logProblem.MatchString(text) {
		level = "error"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, logLine{Time: time.Now().UTC(), Level: level, Text: text})
	if len(b.lines) > logKeep {
		b.lines = append([]logLine(nil), b.lines[len(b.lines)-logKeep:]...)
	}
	return len(p), nil
}

// list returns matching lines, newest first, and how many are kept in all.
func (b *LogBuffer) list(level, words string, since time.Time, limit int) ([]logLine, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	words = strings.ToLower(words)
	out := []logLine{}
	for i := len(b.lines) - 1; i >= 0 && len(out) < limit; i-- {
		l := b.lines[i]
		if !since.IsZero() && l.Time.Before(since) {
			break
		}
		if (level != "" && l.Level != level) || (words != "" && !strings.Contains(strings.ToLower(l.Text), words)) {
			continue
		}
		out = append(out, l)
	}
	return out, len(b.lines)
}

func toolServerLog(_ mcpCall, a map[string]any) (any, error) {
	level := argStr(a, "level")
	if level != "" && level != "error" && level != "info" {
		return nil, errors.New("level is error or info")
	}
	var since time.Time
	if h := argInt(a, "hours", 0, 24*365); h > 0 {
		since = time.Now().Add(-time.Duration(h) * time.Hour)
	}
	lines, kept := ServerLog.list(level, argStr(a, "query"), since, argInt(a, "limit", 100, 500))
	return map[string]any{"lines": lines, "kept": kept,
		"note": "What Pylon printed since it last started (the newest 2,000 entries). Earlier lines are in the node's journal: journalctl -u pylon."}, nil
}
