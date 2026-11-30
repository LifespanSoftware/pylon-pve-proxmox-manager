package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/agent"
	"github.com/pylon-ve/pylon/internal/backup"
)

// Nodes: which cluster nodes can run backups. This Pylon (the hub) runs
// them on its own node; other nodes need a paired Pylon agent.

type nodeView struct {
	Node   string `json:"node"`
	Online bool   `json:"online"` // per Proxmox
	Role   string `json:"role"`   // hub | agent | none
	// Agent, when Role is "agent".
	AgentID   string     `json:"agentId,omitempty"`
	Connected bool       `json:"connected,omitempty"`
	Version   string     `json:"version,omitempty"`
	LastSeen  *time.Time `json:"lastSeen,omitempty"`
	PairedAt  *time.Time `json:"pairedAt,omitempty"`
	PairedBy  string     `json:"pairedBy,omitempty"`
	Remote    string     `json:"remote,omitempty"`
	// VersionMismatch: the agent runs a different Pylon version than the hub.
	VersionMismatch bool `json:"versionMismatch,omitempty"`
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request, ss *session) {
	cfg := s.Cfg.Get()
	var pveNodes []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	err := s.PVE.Do(r.Context(), s.sessionAuth(ss), http.MethodGet, "/nodes", nil, &pveNodes)
	byName := map[string]*nodeView{}
	for _, n := range pveNodes {
		byName[n.Node] = &nodeView{Node: n.Node, Online: n.Status == "online", Role: "none"}
	}
	if byName[cfg.PVE.Node] == nil {
		byName[cfg.PVE.Node] = &nodeView{Node: cfg.PVE.Node, Online: true}
	}
	byName[cfg.PVE.Node].Role = "hub"
	byName[cfg.PVE.Node].Version = backup.Version
	now := time.Now()
	if s.Hub != nil {
		for _, a := range s.Hub.Agents() {
			v := byName[a.Node]
			if v == nil { // paired for a node Proxmox doesn't list (removed, or another cluster)
				v = &nodeView{Node: a.Node}
				byName[a.Node] = v
			}
			if v.Role == "hub" {
				continue
			}
			paired := a.PairedAt
			v.Role, v.AgentID, v.Connected, v.Version, v.PairedAt, v.PairedBy, v.Remote =
				"agent", a.ID, a.Connected(now), a.Version, &paired, a.PairedBy, a.Remote
			if !a.LastSeen.IsZero() {
				seen := a.LastSeen
				v.LastSeen = &seen
			}
			v.VersionMismatch = a.Version != "" && a.Version != backup.Version
		}
	}
	out := make([]nodeView, 0, len(byName))
	for _, v := range byName {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	res := map[string]any{"nodes": out, "hub": cfg.PVE.Node, "version": backup.Version}
	if err != nil {
		res["warning"] = "Couldn't list the cluster's nodes: " + err.Error()
	}
	writeJSON(w, http.StatusOK, res)
}

// hubURL is how agents should reach this hub: the address the browser used.
func hubURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		scheme = p
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = strings.TrimSpace(strings.Split(fh, ",")[0])
	}
	return scheme + "://" + host
}

func (s *Server) newPairCode(w http.ResponseWriter, r *http.Request, ss *session) {
	if s.Hub == nil {
		writeErr(w, http.StatusConflict, errors.New("this Pylon isn't running as a hub"))
		return
	}
	var in struct {
		Node string `json:"node"`
	}
	_ = decode(r, &in)
	code, exp := s.Hub.NewCode(ss.User)
	url := hubURL(r)
	cmd := "pylon agent pair " + url + " " + code
	if strings.HasPrefix(url, "https://") && s.Fingerprint != "" && !s.customDomain(r) {
		cmd += " --fingerprint " + s.Fingerprint
	}
	if in.Node != "" {
		cmd += " --node " + in.Node
	}
	s.audit(r, ss.User, "agent.code", in.Node, "pairing code made, valid until "+exp.Format("15:04"), nil)
	writeJSON(w, http.StatusOK, map[string]any{"code": code, "expires": exp, "hubUrl": url, "command": cmd,
		"fingerprint": s.Fingerprint, "plainHTTP": strings.HasPrefix(url, "http://")})
}

func (s *Server) removeAgent(w http.ResponseWriter, r *http.Request, ss *session) {
	if s.Hub == nil {
		writeErr(w, http.StatusNotFound, errors.New("no agents"))
		return
	}
	a, ok := s.Hub.Remove(r.PathValue("id"))
	var err error
	if !ok {
		err = errors.New("agent not found")
	}
	s.audit(r, ss.User, "agent.remove", a.Node, "", err)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// onAgentPaired records a pairing in the audit log, as the person who made the code.
func (s *Server) onAgentPaired(r *http.Request, a agent.AgentInfo) {
	s.audit(r, a.PairedBy, "agent.pair", a.Node, fmt.Sprintf("agent %s, Pylon %s", a.ID, a.Version), nil)
}
