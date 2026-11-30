// Package agent lets one Pylon (the hub) run backups and restores on other
// nodes through a Pylon agent on each of them.
//
// The hub keeps the UI, jobs, schedules, history and S3 settings. An agent
// only runs vzdump and restores on its own node: it streams backups straight
// to S3 itself, so backup data never passes through the hub.
//
// Agents connect out to the hub (nothing listens on an agent) and long-poll
// for work over HTTPS, so they also work behind NAT or a reverse proxy:
//
//	POST /agent/v1/pair               one-time code → agent id and secret
//	POST /agent/v1/poll               wait up to ~25 s for tasks and cancels
//	POST /agent/v1/tasks/{id}/events  log lines, progress, and the result
//
// An agent authenticates with "Authorization: Bearer <id>.<secret>"; the hub
// keeps only a hash of the secret. The agent pins the hub's TLS certificate
// by its SHA-256 fingerprint, given in the pairing command the hub shows.
package agent

import (
	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/cleanup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
)

// Protocol is bumped when hub and agents can no longer understand each
// other. The hub refuses agents speaking another version.
const Protocol = 1

type Task struct {
	ID      string              `json:"id"`
	Kind    string              `json:"kind"` // backup | restore | cleanup | library | host
	Backup  *backup.BackupSpec  `json:"backup,omitempty"`
	Restore *backup.RestoreSpec `json:"restore,omitempty"`
	Cleanup *CleanupSpec        `json:"cleanup,omitempty"`
	Library *backup.LibrarySpec `json:"library,omitempty"`
	Host    *backup.HostSpec    `json:"host,omitempty"`
}

// CleanupSpec asks an agent to clean up its own node (or preview it).
// Agents from before cleanup answer that they don't know the task kind.
type CleanupSpec struct {
	Rules   config.Cleanup `json:"rules"`
	DryRun  bool           `json:"dryRun"`
	Trigger string         `json:"trigger"`
	User    string         `json:"user,omitempty"`
	// Auth is used for the Proxmox API calls that delete local backups.
	Auth pve.Auth `json:"auth"`
}

type PairRequest struct {
	Code     string `json:"code"`
	Node     string `json:"node"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
}

type PairResponse struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
	Node   string `json:"node"`
}

type PollRequest struct {
	Protocol int      `json:"protocol"`
	Version  string   `json:"version"`
	Node     string   `json:"node"`
	Running  []string `json:"running"` // task ids the agent is working on
}

type PollResponse struct {
	Tasks  []Task   `json:"tasks"`
	Cancel []string `json:"cancel"`
}

type EventsRequest struct {
	Logs  []string `json:"logs,omitempty"`
	Bytes int64    `json:"bytes,omitempty"` // transferred since the last report
	Done  *Done    `json:"done,omitempty"`
}

type Done struct {
	Error   string                `json:"error,omitempty"`
	Backup  *backup.BackupResult  `json:"backup,omitempty"`
	Cleanup *cleanup.Report       `json:"cleanup,omitempty"`
	Library *backup.LibraryResult `json:"library,omitempty"`
	Host    *backup.HostResult    `json:"host,omitempty"`
}

type EventsResponse struct {
	Cancel bool `json:"cancel"`
}
