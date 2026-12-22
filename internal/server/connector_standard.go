package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/kb"
)

// Tools every Lifespan app's connector has under the same names (the admin
// standard), beyond those in mcp.go.

func toolErrorGroups(c mcpCall, a map[string]any) (any, error) {
	f := errlog.Filter{Status: argStr(a, "status"), Source: argStr(a, "source"), Query: argStr(a, "query")}
	switch f.Status {
	case "", "open", "resolved", "all":
	default:
		return nil, errors.New("status is open, resolved or all")
	}
	groups := []map[string]any{}
	for _, g := range c.s.Errors.List(f, argInt(a, "limit", 50, 500)) {
		status := "open"
		if g.Resolved {
			status = "resolved"
		} else if g.Reopened > 0 {
			status = "reopened"
		}
		m := map[string]any{"id": "error:" + g.ID, "source": g.Source, "where": g.Where, "message": g.Message,
			"count": g.Count, "first_seen": g.FirstSeen, "last_seen": g.LastSeen, "status": status}
		if g.Reopened > 0 {
			m["times_reopened"] = g.Reopened
		}
		if g.Resolved {
			m["resolved_at"] = g.ResolvedAt
		}
		groups = append(groups, m)
	}
	open, reopened := c.s.Errors.Counts()
	return map[string]any{"groups": groups, "open": open, "reopened": reopened}, nil
}

func toolNotifications(c mcpCall, a map[string]any) (any, error) {
	unreadOnly, _ := a["unread_only"].(bool)
	limit := argInt(a, "limit", 30, alertKeep)
	list, unread := c.s.alerts.snapshot()
	out := []alert{}
	for _, x := range list {
		if unreadOnly && x.Read {
			continue
		}
		if out = append(out, x); len(out) >= limit {
			break
		}
	}
	return map[string]any{"unread": unread, "notifications": out}, nil
}

// toolProbe runs a check once without a checklist line and without saving it.
func toolProbe(c mcpCall, a map[string]any) (any, error) {
	raw, ok := a["check"]
	if !ok || raw == nil {
		return nil, errors.New("check is required; save_check describes what one looks like")
	}
	b, _ := json.Marshal(raw)
	var sp checkSpec
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, fmt.Errorf("check: %w", err)
	}
	if err := validateSpec(sp, c.s.checkSources()); err != nil {
		return nil, fmt.Errorf("check: %w", err)
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), time.Minute)
	defer cancel()
	return map[string]any{"result": c.s.runCheck(ctx, sp), "saved": false}, nil
}

// personal matches an email address or a Proxmox account (user@realm).
var personal = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9]`)

// toolRemember keeps a lesson in the Knowledge Bank with Pylon's own key.
// It waits for the bank's answer, so Claude knows whether it was kept.
func toolRemember(c mcpCall, a map[string]any) (any, error) {
	kind, content, topic := argStr(a, "kind"), argStr(a, "content"), argStr(a, "topic")
	if kind == "" {
		kind = "fact"
	}
	if !slices.Contains(kb.Kinds, kind) {
		return nil, fmt.Errorf("kind is one of %s", strings.Join(kb.Kinds, ", "))
	}
	if content == "" {
		return nil, errors.New("content is required: one lasting lesson in a sentence or two")
	}
	if len(content) > 1000 {
		return nil, errors.New("keep it under 1,000 characters")
	}
	if personal.MatchString(content + " " + topic) {
		return nil, errors.New("leave out email addresses and user names: the bank keeps lessons, not personal details")
	}
	if topic == "" {
		topic = "pylon"
	}
	bank, _ := c.s.kb()
	if !bank.Configured() {
		return nil, errors.New("the Knowledge Bank isn't set up in Pylon (Settings → Knowledge Bank)")
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), 20*time.Second)
	defer cancel()
	err := bank.Remember(ctx, kind, content, topic)
	c.s.audit(c.r, c.actor(), "connector.remember", topic, clipText(content, 200), err)
	if err != nil {
		return nil, fmt.Errorf("the Knowledge Bank didn't keep it: %w", err)
	}
	return map[string]any{"remembered": true, "kind": kind, "topic": topic}, nil
}
