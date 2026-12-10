package kb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClient(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "kb_pylon_x" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"auth","message":"bad key"}}`))
			return
		}
		switch r.URL.Path {
		case "/api/profile":
			_, _ = w.Write([]byte(`{"memories":[{"content":"a"}]}`))
		case "/api/remember", "/api/feedback":
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			m["path"] = r.URL.Path
			got = append(got, m)
			w.WriteHeader(202) // waiting for review counts as done
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if New("", "").Configured() || New(srv.URL, "").Configured() {
		t.Error("configured without both settings")
	}
	c := New(srv.URL+"/", "kb_pylon_x")
	if _, err := c.Profile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Remember(ctx, "preference", "Updates at 03:30", "updates"); err != nil {
		t.Fatal(err)
	}
	if err := c.Feedback(ctx, "Run job nightly", false, "claude-requests", "rejected"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["source"] != "pylon" || got[0]["kind"] != "preference" || got[1]["approved"] != false || got[1]["note"] != "rejected" {
		t.Errorf("sent %v", got)
	}
	_, err := New(srv.URL, "wrong").Profile(ctx)
	if err == nil || !strings.Contains(err.Error(), "hub key was refused") {
		t.Errorf("bad key: %v", err)
	}
}
