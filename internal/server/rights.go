package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/pylon-ve/pylon/internal/pve"
)

// Rights are what a logged-in person may do in Pylon. Each comes from one
// Proxmox privilege on "/", read when they log in, so access is managed in
// Proxmox (Datacenter → Permissions) like everything else.
type Rights struct {
	// Backup: run jobs and one-off backups, cancel runs. VM.Backup.
	Backup bool `json:"backup"`
	// Restore: restore an archive to a guest. VM.Allocate.
	Restore bool `json:"restore"`
	// Configure: S3 targets, jobs, settings, deleting backups and history,
	// generating keys. Sys.Modify.
	Configure bool `json:"configure"`
	// Audit: read the audit log. Sys.Audit.
	Audit bool `json:"audit"`
	// Users: add, change and remove Proxmox users from Pylon.
	// Permissions.Modify (Proxmox also checks User.Modify itself).
	Users bool `json:"users"`
}

// RightPrivileges maps each right to the Proxmox privilege that grants it.
var RightPrivileges = []struct{ Right, Privilege, Label string }{
	{"backup", "VM.Backup", "Run backups"},
	{"restore", "VM.Allocate", "Restore guests"},
	{"configure", "Sys.Modify", "Change targets, jobs and settings"},
	{"audit", "Sys.Audit", "View the audit log"},
	{"users", "Permissions.Modify", "Manage users"},
}

func (r Rights) Has(right string) bool {
	switch right {
	case "backup":
		return r.Backup
	case "restore":
		return r.Restore
	case "configure":
		return r.Configure
	case "audit":
		return r.Audit
	case "users":
		return r.Users
	}
	return false
}

// Role is a short name for the sidebar.
func (r Rights) Role() string {
	switch {
	case r.Backup && r.Restore && r.Configure:
		return "Administrator"
	case r.Configure:
		return "Configurator"
	case r.Backup || r.Restore:
		return "Operator"
	}
	return "Read-only"
}

// rightsFrom reads Rights from Proxmox's /access/permissions?path=/ answer.
func rightsFrom(perms map[string]map[string]int) Rights {
	root := perms["/"]
	return Rights{
		Backup:    root["VM.Backup"] == 1,
		Restore:   root["VM.Allocate"] == 1,
		Configure: root["Sys.Modify"] == 1,
		Audit:     root["Sys.Audit"] == 1 || root["Sys.Modify"] == 1,
		Users:     root["Permissions.Modify"] == 1 && root["User.Modify"] == 1,
	}
}

func (s *Server) lookupRights(ctx context.Context, a pve.Auth) Rights {
	var perms map[string]map[string]int
	_ = s.PVE.Do(ctx, a, http.MethodGet, "/access/permissions", url.Values{"path": {"/"}}, &perms)
	return rightsFrom(perms)
}

// need wraps a handler so it only runs for people with the given right.
func (s *Server) need(right string, h func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	priv := ""
	for _, p := range RightPrivileges {
		if p.Right == right {
			priv = p.Privilege
		}
	}
	return s.authed(func(w http.ResponseWriter, r *http.Request, ss *session) {
		s.mu.Lock()
		ok := ss.Rights.Has(right)
		s.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "you need " + priv + " on / in Proxmox to do this"})
			return
		}
		h(w, r, ss)
	})
}
