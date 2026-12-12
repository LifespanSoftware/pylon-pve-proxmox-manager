// Package config holds Pylon's persistent settings: how to reach Proxmox VE,
// the S3 backup targets and the backup jobs. Everything lives in one JSON file
// (mode 0600, because it holds S3 secrets) inside the data directory.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type PVE struct {
	// URL of the PVE API, normally https://127.0.0.1:8006 when Pylon runs on the node.
	URL string `json:"url"`
	// InsecureTLS skips certificate checks (PVE ships a self-signed cert).
	InsecureTLS bool `json:"insecureTLS"`
	// API token used by the backup scheduler, which runs without a logged-in user.
	// Format: USER@REALM!TOKENID=SECRET
	APIToken string `json:"apiToken,omitempty"`
	// Node is the name of the node this Pylon instance runs on. Backups run here.
	Node string `json:"node"`
	// DumpDir is where restores stage the archive before handing it to PVE.
	DumpDir string `json:"dumpDir"`
	// DumpStorage is the PVE storage id whose dump directory is DumpDir.
	DumpStorage string `json:"dumpStorage"`
	// VzdumpPath lets tests and demo mode swap the real binary.
	VzdumpPath string `json:"vzdumpPath,omitempty"`
}

// Target kinds: where a target keeps its backups. All use the same layout.
const (
	TargetS3     = "s3"     // an S3-compatible bucket
	TargetFolder = "folder" // a folder on the node: a local disk or something already mounted
	TargetSMB    = "smb"    // an SMB share Pylon mounts itself
)

type Target struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind is s3 (also when empty, for targets from before 0.8), folder or smb.
	Kind string `json:"kind,omitempty"`
	// Path is a folder target's absolute path on the node.
	Path string `json:"path,omitempty"`
	// Share is an SMB target's //server/share. AccessKey and SecretKey hold
	// its user name and password; Domain is optional.
	Share      string `json:"share,omitempty"`
	Domain     string `json:"domain,omitempty"`
	SMBVersion string `json:"smbVersion,omitempty"` // e.g. 3.0; empty lets the client choose

	Endpoint  string `json:"endpoint"` // host[:port], no scheme
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix,omitempty"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey,omitempty"`
	UseSSL    bool   `json:"useSSL"`
	PathStyle bool   `json:"pathStyle"`
	// StorageClass, e.g. STANDARD_IA or GLACIER_IR on AWS. Empty = provider default.
	StorageClass string `json:"storageClass,omitempty"`
	// PartSizeMB for multipart uploads. Default 64.
	PartSizeMB int `json:"partSizeMB,omitempty"`
}

type Retention struct {
	KeepLast    int `json:"keepLast"`
	KeepDaily   int `json:"keepDaily"`
	KeepWeekly  int `json:"keepWeekly"`
	KeepMonthly int `json:"keepMonthly"`
	KeepYearly  int `json:"keepYearly"`
}

func (r Retention) Empty() bool {
	return r.KeepLast == 0 && r.KeepDaily == 0 && r.KeepWeekly == 0 && r.KeepMonthly == 0 && r.KeepYearly == 0
}

type Job struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	Schedule string `json:"schedule"` // cron, 5 fields, e.g. "30 2 * * *"
	TargetID string `json:"targetId"`
	// Guests to back up. Empty with All=true means every guest on this node.
	VMIDs    []int  `json:"vmids"`
	All      bool   `json:"all"`
	Exclude  []int  `json:"exclude,omitempty"`
	Mode     string `json:"mode"`     // snapshot | suspend | stop
	Compress string `json:"compress"` // zstd | gzip | lzo | none
	// Encryption: an age public key (age1...) or a passphrase. Data is encrypted
	// on the host before upload; S3 never sees plaintext.
	EncryptRecipient  string    `json:"encryptRecipient,omitempty"`
	EncryptPassphrase string    `json:"encryptPassphrase,omitempty"`
	Retention         Retention `json:"retention"`
	Notes             string    `json:"notes,omitempty"`
	// BandwidthMBps limits upload speed; 0 = unlimited.
	BandwidthMBps int `json:"bandwidthMBps,omitempty"`
	// Options are extra vzdump options (allowlisted, see backup.OptionSpecs).
	Options []VzdumpOption `json:"options,omitempty"`
	// VerifyAfter reads each new archive back from S3 and checks it (see
	// backup.VerifyArchive) before retention runs.
	VerifyAfter bool `json:"verifyAfter,omitempty"`
	// NoSuccessEmail stops Proxmox emailing "vzdump backup status: backup
	// successful" for each guest. Failures are still Pylon's own alerts (and
	// Proxmox's mail, if a mailto is set in /etc/vzdump.conf).
	NoSuccessEmail bool `json:"noSuccessEmail,omitempty"`
}

// VzdumpOption is one extra vzdump option, e.g. {Key: "ionice", Value: "7"}.
// A list rather than a map because some options (exclude-path) repeat.
type VzdumpOption struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Access controls who may sign in where.
type Access struct {
	// AllowRootOnCustomDomain lets root@pam sign in when Pylon is reached by
	// a domain name rather than localhost, an IP address or the node's own
	// name. Off by default: on a public domain, use a named account.
	AllowRootOnCustomDomain bool `json:"allowRootOnCustomDomain,omitempty"`
	// LocalNames are extra host names treated like the node's own name, e.g.
	// an internal DNS name such as pve.home.lan.
	LocalNames []string `json:"localNames,omitempty"`
}

type Config struct {
	Listen  string   `json:"listen"`
	PVE     PVE      `json:"pve"`
	Access  Access   `json:"access"`
	Targets []Target `json:"targets"`
	Jobs    []Job    `json:"jobs"`
	// Cleanup removes old logs and old local vzdump backups from the node
	// Pylon runs on (never anything in S3).
	Cleanup Cleanup `json:"cleanup"`
	// HostBackup copies each node's own configuration to S3.
	HostBackup HostBackup `json:"hostBackup"`
	// Connector lets Claude (or another MCP client) read Pylon and ask for
	// changes, over /mcp with OAuth.
	Connector Connector `json:"connector"`
	// Email is the SMTP server Pylon sends mail through (alerts, invites).
	Email Email `json:"email"`
	// Alerts says where new problems are sent besides the bell in Pylon.
	Alerts Alerts `json:"alerts"`
	// KnowledgeBank is the owner's Knowledge Bank hub, for feedback and
	// lasting facts. KNOWLEDGE_BANK_URL and KNOWLEDGE_BANK_KEY override it.
	KnowledgeBank KnowledgeBank `json:"knowledgeBank"`
	// Features switches parts of Pylon on or off (see server.Features);
	// a feature not listed has its default.
	Features map[string]bool `json:"features,omitempty"`
	// Maintenance keeps everyone but admins out of Pylon, with a message.
	Maintenance Maintenance `json:"maintenance"`
	// SessionSecret signs session cookies.
	SessionSecret string `json:"sessionSecret"`
}

// Email: an SMTP server. Security is "starttls" (port 587), "tls" (465) or
// "none" (a relay on the local network).
type Email struct {
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Security string `json:"security,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	From     string `json:"from,omitempty"`
	// SkipVerify accepts any certificate (a relay with a self-signed one).
	SkipVerify bool `json:"skipVerify,omitempty"`
}

// Configured: there's enough to send mail.
func (e Email) Configured() bool { return e.Host != "" && e.From != "" }

// Alerts: new problems always go to the bell; these send them on as well.
type Alerts struct {
	// Email sends each alert to these addresses (needs Email set up).
	Email   bool     `json:"email"`
	EmailTo []string `json:"emailTo,omitempty"`
	// Ntfy posts each alert to an ntfy topic URL, e.g. https://ntfy.sh/my-pylon,
	// which the ntfy app shows as a push notification.
	NtfyURL   string `json:"ntfyUrl,omitempty"`
	NtfyToken string `json:"ntfyToken,omitempty"`
	// Warnings sends warnings too (partial backups, storage over 90%);
	// otherwise only failures go out. The bell shows both.
	Warnings bool `json:"warnings,omitempty"`
}

type KnowledgeBank struct {
	URL string `json:"url,omitempty"`
	Key string `json:"key,omitempty"`
}

type Maintenance struct {
	Enabled bool      `json:"enabled"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	By      string    `json:"by,omitempty"`
}

// AgeRule deletes files older than Days, when Enabled.
type AgeRule struct {
	Enabled bool `json:"enabled"`
	Days    int  `json:"days"`
}

// BackupCleanup deletes local vzdump backups older than Days, always keeping
// the newest KeepPerGuest of each guest on each storage.
type BackupCleanup struct {
	Enabled      bool `json:"enabled"`
	Days         int  `json:"days"`
	KeepPerGuest int  `json:"keepPerGuest"`
}

type Cleanup struct {
	// Auto runs the cleanup once a day with these rules.
	Auto bool `json:"auto"`
	// Logs: rotated log files under /var/log (syslog.2.gz, pveproxy/access.log.1…).
	Logs AgeRule `json:"logs"`
	// Journal: archived systemd journal files.
	Journal AgeRule `json:"journal"`
	// Tasks: Proxmox task logs under /var/log/pve/tasks.
	Tasks AgeRule `json:"tasks"`
	// Backups: vzdump archives on this node's backup storages (not PBS).
	Backups BackupCleanup `json:"backups"`
}

// HostBackup is the daily copy of every node's configuration (/etc/pve,
// network, hosts, SSH host keys, apt sources, package list…) to S3. It holds
// secrets, so it is always encrypted: to an age public key (recommended) or
// a passphrase.
type HostBackup struct {
	Enabled  bool   `json:"enabled"`
	TargetID string `json:"targetId"`
	Schedule string `json:"schedule"` // cron, in the node's time zone
	// Keep is how many copies of each node are kept; older ones are deleted.
	Keep              int    `json:"keep"`
	EncryptRecipient  string `json:"encryptRecipient,omitempty"`
	EncryptPassphrase string `json:"encryptPassphrase,omitempty"`
	// ExtraPaths are more files or folders to include, absolute paths.
	ExtraPaths []string `json:"extraPaths,omitempty"`
}

// Connector settings. Everything is off until an admin turns it on.
type Connector struct {
	// Enabled allows MCP clients to connect (each still needs an admin's
	// approval when it signs in).
	Enabled bool `json:"enabled"`
	// AllowRequests lets Claude suggest improvements and ask for changes;
	// a change waits until an admin approves it in Pylon.
	AllowRequests bool `json:"allowRequests"`
	// RunJobsNow lets a requested backup run start at once, without waiting
	// for approval (it's still in the audit log).
	RunJobsNow bool `json:"runJobsNow"`
}

// DefaultCleanup is what a new install (or one from before cleanup) starts with.
func DefaultCleanup() Cleanup {
	return Cleanup{
		Logs:    AgeRule{Enabled: true, Days: 30},
		Journal: AgeRule{Enabled: true, Days: 30},
		Tasks:   AgeRule{Enabled: false, Days: 180},
		Backups: BackupCleanup{Enabled: false, Days: 30, KeepPerGuest: 2},
	}
}

type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
	key  []byte // encrypts secrets in the file (see secrets.go)
}

func Defaults() Config {
	return Config{
		Listen: ":8443",
		PVE: PVE{
			URL:         "https://127.0.0.1:8006",
			InsecureTLS: true,
			DumpDir:     "/var/lib/vz/dump",
			DumpStorage: "local",
			VzdumpPath:  "vzdump",
		},
		Targets:    []Target{},
		Jobs:       []Job{},
		Cleanup:    DefaultCleanup(),
		HostBackup: HostBackup{Schedule: "40 3 * * *", Keep: 14},
	}
}

// Open loads the config file, creating it with defaults if missing.
func Open(path string) (*Store, error) {
	s := &Store{path: path, cfg: Defaults()}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if h, err := os.Hostname(); err == nil {
			s.cfg.PVE.Node = h
		}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &s.cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	key, err := loadOrCreateKey(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("secret key: %w", err)
	}
	s.key = key
	if err := secretFields(&s.cfg, func(field string, v *string) error {
		p, err := unseal(key, field, *v)
		*v = p
		return err
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.cfg.SessionSecret == "" {
		s.cfg.SessionSecret = NewID(32)
	}
	if s.cfg.Targets == nil {
		s.cfg.Targets = []Target{}
	}
	if s.cfg.Jobs == nil {
		s.cfg.Jobs = []Job{}
	}
	return s, s.saveLocked()
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.cfg)
}

// Update applies fn to a copy of the config and persists it if fn succeeds.
func (s *Store) Update(fn func(c *Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := clone(s.cfg)
	if err := fn(&c); err != nil {
		return err
	}
	s.cfg = c
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	// 0711: others may pass through (unprivileged container backups run as a
	// mapped uid that must reach vzdump's temp dir below) but not list it.
	// The files in it are 0600.
	if err := os.MkdirAll(filepath.Dir(s.path), 0o711); err != nil {
		return err
	}
	onDisk := clone(s.cfg)
	if err := secretFields(&onDisk, func(field string, v *string) error {
		sealed, err := seal(s.key, field, *v)
		*v = sealed
		return err
	}); err != nil {
		return err
	}
	b, err := json.MarshalIndent(onDisk, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func clone(c Config) Config {
	b, _ := json.Marshal(c)
	var out Config
	_ = json.Unmarshal(b, &out)
	return out
}

func NewID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// KindOf is the target's kind, s3 when unset.
func (t Target) KindOf() string {
	if t.Kind == "" {
		return TargetS3
	}
	return t.Kind
}

// Where is a short description of where the target stores files, for logs
// and the audit log.
func (t Target) Where() string {
	sub := strings.Trim(t.Prefix, "/")
	join := func(base string) string {
		if sub == "" {
			return base
		}
		return strings.TrimRight(base, "/") + "/" + sub
	}
	switch t.KindOf() {
	case TargetFolder:
		return join(t.Path)
	case TargetSMB:
		return join(t.Share)
	}
	return join("s3://"+t.Bucket) + " (" + t.Endpoint + ")"
}

func (c Config) Target(id string) (Target, bool) {
	for _, t := range c.Targets {
		if t.ID == id {
			return t, true
		}
	}
	return Target{}, false
}

func (c Config) Job(id string) (Job, bool) {
	for _, j := range c.Jobs {
		if j.ID == id {
			return j, true
		}
	}
	return Job{}, false
}
