package server

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/pylon-ve/pylon/internal/backup"
)

type changelogEntry struct {
	Version string `json:"version"`        // "0.6.0", or "Unreleased"
	Date    string `json:"date,omitempty"` // "2026-11-30"
	Notes   string `json:"notes"`          // the section's Markdown
	Current bool   `json:"current"`        // the version that's running
}

var versionHeading = regexp.MustCompile(`^## \[([^\]]+)\](?:\s*-\s*(\S+))?`)

// parseChangelog splits Keep a Changelog Markdown into its version sections,
// newest first. An empty Unreleased section is left out.
func parseChangelog(md, running string) []changelogEntry {
	out := []changelogEntry{}
	var cur *changelogEntry
	var body []string
	flush := func() {
		if cur == nil {
			return
		}
		cur.Notes = strings.TrimSpace(strings.Join(body, "\n"))
		if !(cur.Version == "Unreleased" && cur.Notes == "") {
			out = append(out, *cur)
		}
		cur, body = nil, nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r", ""), "\n") {
		if m := versionHeading.FindStringSubmatch(line); m != nil {
			flush()
			cur = &changelogEntry{Version: m[1], Date: m[2], Current: "v"+m[1] == running || m[1] == running}
			continue
		}
		if strings.HasPrefix(line, "[") && strings.Contains(line, "]: http") { // link references at the end
			continue
		}
		if cur != nil {
			body = append(body, line)
		}
	}
	flush()
	return out
}

// getChangelog serves GET /api/changelog: the changelog built into this Pylon.
func (s *Server) getChangelog(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, map[string]any{"version": backup.Version, "entries": parseChangelog(s.Changelog, backup.Version)})
}
