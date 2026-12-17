package server

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Pylon has no public pages, so search engines must be kept out of all of
// them (ADMIN_STANDARD.md → Search engines → Kept out of search). This reads
// each page's HTML as the server sends it, without running any JavaScript,
// the way a crawler first sees it.
func TestKeptOutOfSearch(t *testing.T) {
	if _, err := fs.Stat(distFS, "dist/index.html"); err != nil {
		// The web UI isn't built (no `make web`): serve web/index.html, the
		// page Vite builds from, which carries the same tags.
		webDist = os.DirFS("../../web")
		t.Cleanup(func() { webDist = nil })
	}
	e := newEnv(t)
	robotsMeta := regexp.MustCompile(`(?i)<meta\s+name="robots"\s+content="([^"]*)"`)

	// The sign-in page, the signed-in pages and any other address all get the
	// app's one HTML page; none may be indexed.
	for _, path := range []string{"/", "/login", "/settings", "/backups", "/users", "/updates", "/oauth/consent/abc", "/no-such-page"} {
		w := e.do("GET", path, "", nil)
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
		if h := w.Header().Get("X-Robots-Tag"); !strings.Contains(h, "noindex") {
			t.Errorf("%s: X-Robots-Tag %q, want noindex", path, h)
		}
		m := robotsMeta.FindStringSubmatch(w.Body.String())
		if m == nil || !strings.Contains(m[1], "noindex") {
			t.Errorf("%s: no <meta name=\"robots\" content=\"noindex\"> in the HTML", path)
		}
	}

	// Everything else the server answers says noindex too.
	for _, path := range []string{"/health", "/api/login-info", "/api/me", "/.well-known/oauth-authorization-server"} {
		if h := e.do("GET", path, "", nil).Header().Get("X-Robots-Tag"); !strings.Contains(h, "noindex") {
			t.Errorf("%s: X-Robots-Tag %q, want noindex", path, h)
		}
	}

	// robots.txt turns every crawler away from the whole app.
	w := e.do("GET", "/robots.txt", "", nil)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("robots.txt: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if body := w.Body.String(); !strings.Contains(body, "User-agent: *") || !regexp.MustCompile(`(?m)^Disallow: /$`).MatchString(body) {
		t.Fatalf("robots.txt doesn't disallow everything:\n%s", body)
	}
}
