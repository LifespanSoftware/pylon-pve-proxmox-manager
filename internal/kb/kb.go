// Package kb sends Pylon's feedback and lasting facts to the owner's
// Knowledge Bank through the Tavvi.app API ({TAVVI_API_URL}/v1/memory, with
// Pylon's app key, TAVVI_APP_KEY, from Network Manager > Apps). Pylon has no
// AI of its own, so it only uses the bank's learning API. Calls are
// fire-and-forget with a short timeout: they never hold up or fail Pylon's
// own work.
package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const Timeout = 4 * time.Second

// DefaultURL is the API's address when none is set.
const DefaultURL = "https://api.tavvi.app"

// Kinds of memory the bank takes.
var Kinds = []string{"preference", "fact", "lesson", "pattern", "goal"}

type Client struct {
	URL  string
	Key  string
	HTTP *http.Client
}

func New(url, key string) *Client {
	url = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(url), "/"), "/v1")
	if url == "" {
		url = DefaultURL
	}
	return &Client{URL: url, Key: strings.TrimSpace(key), HTTP: &http.Client{Timeout: Timeout}}
}

// Configured: there's an app key (the address has a default).
func (c *Client) Configured() bool { return c != nil && c.Key != "" }

func (c *Client) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	if !c.Configured() {
		return nil, errors.New("the Knowledge Bank isn't set up")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("User-Agent", "pylon")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach the Knowledge Bank: %w", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(out))
		var e struct {
			Error any `json:"error"`
		}
		if json.Unmarshal(out, &e) == nil && e.Error != nil {
			if m, ok := e.Error.(map[string]any); ok {
				msg = fmt.Sprint(m["message"])
			} else {
				msg = fmt.Sprint(e.Error)
			}
		}
		if resp.StatusCode == http.StatusUnauthorized {
			msg = "the app key was refused"
		}
		return nil, fmt.Errorf("Knowledge Bank answered %s: %s", resp.Status, clip(msg, 200))
	}
	return out, nil
}

// Remember stores one lasting fact. kind is one of Kinds.
func (c *Client) Remember(ctx context.Context, kind, content, topic string) error {
	_, err := c.do(ctx, http.MethodPost, "/v1/memory/remember", map[string]any{"kind": kind, "content": clip(content, 1000), "topic": topic, "source": "pylon"})
	return err
}

// Feedback says the owner approved or turned down something.
func (c *Client) Feedback(ctx context.Context, content string, approved bool, topic, note string) error {
	body := map[string]any{"content": clip(content, 1000), "approved": approved, "topic": topic, "source": "pylon"}
	if note != "" {
		body["note"] = clip(note, 500)
	}
	_, err := c.do(ctx, http.MethodPost, "/v1/memory/feedback", body)
	return err
}

// Profile is what the bank knows for Pylon; Pylon only uses it to test the
// connection and to say how many memories there are.
func (c *Client) Profile(ctx context.Context) (map[string]any, error) {
	b, err := c.do(ctx, http.MethodGet, "/v1/memory/profile", nil)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("the Knowledge Bank's answer wasn't JSON: %w", err)
	}
	return out, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
