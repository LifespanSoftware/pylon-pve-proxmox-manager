package server

import (
	"os"
	"strings"
	"testing"
)

func TestParseChangelog(t *testing.T) {
	md, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	list := parseChangelog(string(md), "v0.5.0")
	if len(list) < 5 {
		t.Fatalf("only %d sections", len(list))
	}
	var cur *changelogEntry
	for i := range list {
		if list[i].Version == "Unreleased" && list[i].Notes == "" {
			t.Error("empty Unreleased section kept")
		}
		if list[i].Current {
			cur = &list[i]
		}
		if strings.Contains(list[i].Notes, "]: https://github.com") {
			t.Errorf("%s has link references in its notes", list[i].Version)
		}
	}
	if cur == nil || cur.Version != "0.5.0" || cur.Date != "2026-11-30" || !strings.Contains(cur.Notes, "### Added") {
		t.Fatalf("running version: %+v", cur)
	}
	if list[0].Version == "0.5.0" {
		t.Error("newest first: 0.6.0 should come before 0.5.0")
	}
}
