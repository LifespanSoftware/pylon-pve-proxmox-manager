package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// ---- settings ----

type settingsView struct {
	Node        string `json:"node"`
	PVEURL      string `json:"pveUrl"`
	InsecureTLS bool   `json:"insecureTLS"`
	DumpDir     string `json:"dumpDir"`
	DumpStorage string `json:"dumpStorage"`
	HasAPIToken bool   `json:"hasApiToken"`
	APITokenID  string `json:"apiTokenId"`
	APIToken    string `json:"apiToken,omitempty"`       // write-only: "user@realm!id=secret"
	TokenSecret string `json:"apiTokenSecret,omitempty"` // write-only: secret, with apiTokenId
	Warning     string `json:"warning,omitempty"`
	// Sign-in: nil leaves the setting as it is.
	AllowRootOnCustomDomain *bool     `json:"allowRootOnCustomDomain,omitempty"`
	LocalNames              *[]string `json:"localNames,omitempty"`
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, s.settings(""))
}

func (s *Server) settings(warning string) settingsView {
	c := s.Cfg.Get().PVE
	v := settingsView{Node: c.Node, PVEURL: c.URL, InsecureTLS: c.InsecureTLS, DumpDir: c.DumpDir,
		DumpStorage: c.DumpStorage, HasAPIToken: c.APIToken != ""}
	if i := strings.Index(c.APIToken, "="); i > 0 {
		v.APITokenID = c.APIToken[:i]
	}
	v.Warning = warning
	acc := s.Cfg.Get().Access
	names := append([]string{}, acc.LocalNames...)
	v.AllowRootOnCustomDomain, v.LocalNames = &acc.AllowRootOnCustomDomain, &names
	return v
}

// Proxmox shows a new token as Token ID "user@realm!name" plus a Secret.
var tokenIDRE = regexp.MustCompile(`^[^\s@!=]+@[^\s!=]+![A-Za-z][A-Za-z0-9._-]*$`)

// parseToken accepts the Token ID and Secret as Proxmox shows them, or the
// combined "user@realm!name=secret" form in the ID field.
func parseToken(id, secret string) (string, error) {
	id, secret = strings.TrimSpace(id), strings.TrimSpace(secret)
	id = strings.TrimPrefix(id, "PVEAPIToken=")
	if i := strings.Index(id, "="); i > 0 && secret == "" {
		id, secret = id[:i], id[i+1:]
	}
	if !tokenIDRE.MatchString(id) {
		if !strings.Contains(id, "!") {
			return "", errors.New("Token ID must be the full ID Proxmox shows after creating the token, like root@pam!pylon")
		}
		return "", fmt.Errorf("%q isn't a valid Token ID; it should look like root@pam!pylon", id)
	}
	if secret == "" || strings.ContainsAny(secret, " \t=") {
		return "", errors.New("paste the token's Secret (a long id like 0f1e2d3c-…) that Proxmox showed when you created it")
	}
	return id + "=" + secret, nil
}

// checkToken asks Proxmox whether the token works and can back up guests.
// It returns an error if Proxmox rejects the token, and a warning if it works
// but lacks backup permissions (usually Privilege Separation left on).
func (s *Server) checkToken(ctx context.Context, token string) (warning string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var perms map[string]map[string]int
	if err := s.PVE.Do(ctx, pve.Auth{APIToken: token}, http.MethodGet, "/access/permissions", nil, &perms); err != nil {
		var ae *pve.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			return "", errors.New("Proxmox rejected this token. Check the Token ID and Secret, and that the token hasn't expired")
		}
		return "", fmt.Errorf("couldn't check the token with Proxmox: %w", err)
	}
	has := func(priv string) bool {
		for _, p := range perms {
			if p[priv] == 1 {
				return true
			}
		}
		return false
	}
	var missing []string
	for _, priv := range []string{"VM.Audit", "VM.Backup"} {
		if !has(priv) {
			missing = append(missing, priv)
		}
	}
	if len(missing) > 0 {
		return "Saved, but this token can't back up guests yet (missing " + strings.Join(missing, ", ") + "). " +
			"In Proxmox, edit the token and untick Privilege Separation, or grant it permissions under " +
			"Datacenter → Permissions → Add → API Token Permission.", nil
	}
	return "", nil
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, ss *session) {
	var in settingsView
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	before := s.Cfg.Get().PVE
	beforeAcc := s.Cfg.Get().Access
	var localNames []string
	if in.LocalNames != nil {
		for _, n := range *in.LocalNames {
			n = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n)), ".")
			if n == "" {
				continue
			}
			if strings.ContainsAny(n, " /:@") {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("%q isn't a host name", n))
				return
			}
			if !slices.Contains(localNames, n) {
				localNames = append(localNames, n)
			}
		}
	}
	// Don't let root lock itself out mid-session: if this change would block
	// root on the address it's using, refuse.
	if isRootUser(ss.User) {
		trialCfg := s.Cfg.Get()
		if in.AllowRootOnCustomDomain != nil {
			trialCfg.Access.AllowRootOnCustomDomain = *in.AllowRootOnCustomDomain
		}
		if in.LocalNames != nil {
			trialCfg.Access.LocalNames = localNames
		}
		if !trialCfg.Access.AllowRootOnCustomDomain && s.customDomainWith(r, trialCfg.Access) {
			writeErr(w, http.StatusBadRequest, errors.New("that would sign you out: root can't use Pylon on "+requestHost(r)+
				" with these settings. Sign in with your own administrator account, or open Pylon by the node's IP address, then change it"))
			return
		}
	}
	var token, warning string
	if in.APIToken != "" || in.TokenSecret != "" || (in.APITokenID != "" && in.APITokenID != s.settings("").APITokenID) {
		id := in.APITokenID
		if in.APIToken != "" {
			id = in.APIToken
		}
		var err error
		if token, err = parseToken(id, in.TokenSecret); err != nil {
			s.audit(r, ss.User, "settings.token", "", "", err)
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if warning, err = s.checkToken(r.Context(), token); err != nil {
			s.audit(r, ss.User, "settings.token", tokenName(token), "", err)
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	err := s.Cfg.Update(func(c *config.Config) error {
		if in.Node != "" {
			c.PVE.Node = in.Node
		}
		if in.DumpDir != "" {
			c.PVE.DumpDir = in.DumpDir
		}
		if in.DumpStorage != "" {
			c.PVE.DumpStorage = in.DumpStorage
		}
		if token != "" {
			c.PVE.APIToken = token
		}
		if in.AllowRootOnCustomDomain != nil {
			c.Access.AllowRootOnCustomDomain = *in.AllowRootOnCustomDomain
		}
		if in.LocalNames != nil {
			c.Access.LocalNames = localNames
		}
		return nil
	})
	after := s.Cfg.Get().PVE
	afterAcc := s.Cfg.Get().Access
	if ch := changes(
		"root on custom domains", allowed(beforeAcc.AllowRootOnCustomDomain), allowed(afterAcc.AllowRootOnCustomDomain),
		"local names", strings.Join(beforeAcc.LocalNames, ", "), strings.Join(afterAcc.LocalNames, ", ")); ch != "" {
		s.audit(r, ss.User, "settings.access", "", ch, err)
	}
	if token != "" {
		s.audit(r, ss.User, "settings.token", tokenName(token), warning, err)
	}
	if ch := changes(
		"node", before.Node, after.Node,
		"dump directory", before.DumpDir, after.DumpDir,
		"dump storage", before.DumpStorage, after.DumpStorage); ch != "" || err != nil {
		s.audit(r, ss.User, "settings.update", "", ch, err)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.settings(warning))
}

// ---- targets ----

type targetView struct {
	config.Target
	HasSecret bool `json:"hasSecret"`
}

func viewTarget(t config.Target) targetView {
	v := targetView{Target: t, HasSecret: t.SecretKey != ""}
	v.SecretKey = ""
	return v
}

func (s *Server) listTargets(w http.ResponseWriter, r *http.Request, _ *session) {
	out := []targetView{}
	for _, t := range s.Cfg.Get().Targets {
		out = append(out, viewTarget(t))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) saveTarget(w http.ResponseWriter, r *http.Request, ss *session) {
	var in config.Target
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	if err := checkTarget(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var saved, old config.Target
	err := s.Cfg.Update(func(c *config.Config) error {
		if id == "" {
			if in.SecretKey == "" && in.Kind == config.TargetS3 {
				return errors.New("secret key is required")
			}
			in.ID = config.NewID(6)
			c.Targets = append(c.Targets, in)
			saved = in
			return nil
		}
		for i, t := range c.Targets {
			if t.ID == id {
				old = t
				in.ID = id
				if in.SecretKey == "" {
					in.SecretKey = t.SecretKey
				}
				c.Targets[i] = in
				saved = in
				return nil
			}
		}
		return errors.New("target not found")
	})
	if id == "" {
		s.audit(r, ss.User, "target.create", quoted("target", in.Name), in.Where(), err)
	} else {
		s.audit(r, ss.User, "target.update", quoted("target", in.Name), targetChanges(old, in), err)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, viewTarget(saved))
}

func (s *Server) deleteTarget(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PathValue("id")
	name := id
	if t, ok := s.Cfg.Get().Target(id); ok {
		name = t.Name
	}
	err := s.Cfg.Update(func(c *config.Config) error {
		for _, j := range c.Jobs {
			if j.TargetID == id {
				return fmt.Errorf("target is used by job %q", j.Name)
			}
		}
		for i, t := range c.Targets {
			if t.ID == id {
				c.Targets = append(c.Targets[:i], c.Targets[i+1:]...)
				return nil
			}
		}
		return errors.New("target not found")
	})
	s.audit(r, ss.User, "target.delete", quoted("target", name), "", err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// testTarget accepts a full target (from the form). If it has an id and no
// secret, the stored secret is used, so editing doesn't require re-typing it.
func (s *Server) testTarget(w http.ResponseWriter, r *http.Request, _ *session) {
	var in config.Target
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ID != "" {
		if t, ok := s.Cfg.Get().Target(in.ID); ok {
			if in.Name == "" { // test the saved target as-is
				in = t
			}
			if in.SecretKey == "" {
				in.SecretKey = t.SecretKey
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	err := checkTarget(&in)
	var st *s3store.Store
	if err == nil {
		st, err = s3store.NewContext(ctx, in)
	}
	if err == nil {
		err = st.Test(ctx)
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// checkTarget checks a target from the form has what its kind needs, and
// tidies it (the kind set, an SMB share written //server/share).
func checkTarget(t *config.Target) error {
	t.Kind = t.KindOf()
	if strings.TrimSpace(t.Name) == "" {
		return errors.New("give the target a name")
	}
	switch t.Kind {
	case config.TargetS3:
		if t.Endpoint == "" || t.Bucket == "" || t.AccessKey == "" {
			return errors.New("name, endpoint, bucket and access key are required")
		}
	case config.TargetFolder:
		t.Path = filepath.Clean(strings.TrimSpace(t.Path))
		if !filepath.IsAbs(t.Path) || t.Path == "/" {
			return errors.New("the folder must be a full path on the node, such as /mnt/backups")
		}
		for _, bad := range []string{"/etc", "/proc", "/sys", "/dev", "/run", "/boot", "/usr", "/bin", "/sbin", "/lib", "/var/lib/pylon"} {
			if t.Path == bad || strings.HasPrefix(t.Path, bad+"/") {
				return fmt.Errorf("choose a folder outside %s", bad)
			}
		}
	case config.TargetSMB:
		t.Share = s3store.NormalizeShare(t.Share)
		if !s3store.ValidShare(t.Share) {
			return errors.New("the share should look like //server/share")
		}
		if v := strings.TrimSpace(t.SMBVersion); v != "" && !smbVersionRE.MatchString(v) {
			return errors.New("the SMB version should look like 3.0, 2.1 or 3.1.1")
		}
	default:
		return fmt.Errorf("unknown target kind %q", t.Kind)
	}
	return nil
}

var smbVersionRE = regexp.MustCompile(`^[1-3](\.[0-9]{1,2}){1,2}$`)

func (s *Server) store(id string) (*s3store.Store, error) {
	t, ok := s.Cfg.Get().Target(id)
	if !ok {
		return nil, errors.New("target not found")
	}
	return s3store.New(t)
}

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request, _ *session) {
	st, err := s.store(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	list, err := st.List(r.Context(), r.URL.Query().Get("node"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	// Each backup with its latest check, if it has been checked.
	type backupView struct {
		s3store.Backup
		Verify *backup.Verification `json:"verify,omitempty"`
	}
	checked := s.Run.Verified(r.PathValue("id"))
	out := make([]backupView, 0, len(list))
	for _, b := range list {
		v := backupView{Backup: b}
		if c, ok := checked[b.Key]; ok {
			v.Verify = &c
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getManifest(w http.ResponseWriter, r *http.Request, _ *session) {
	st, err := s.store(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	m, err := st.GetManifest(r.Context(), r.URL.Query().Get("key"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request, ss *session) {
	key := r.URL.Query().Get("key")
	st, err := s.store(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	err = st.Delete(r.Context(), key)
	s.audit(r, ss.User, "backup.delete", key, "from target "+s.targetName(r.PathValue("id")), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- jobs ----

type jobView struct {
	config.Job
	HasPassphrase bool        `json:"hasPassphrase"`
	Next          *time.Time  `json:"next,omitempty"`
	LastRun       *backup.Run `json:"lastRun,omitempty"`
}

func (s *Server) viewJob(j config.Job, runs []*backup.Run) jobView {
	v := jobView{Job: j, HasPassphrase: j.EncryptPassphrase != "", Next: s.Sched.Next(j.ID)}
	v.EncryptPassphrase = ""
	for _, r := range runs {
		if r.JobID == j.ID && r.Kind == "backup" {
			v.LastRun = r
			break
		}
	}
	return v
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request, _ *session) {
	runs := s.Run.Runs()
	out := []jobView{}
	for _, j := range s.Cfg.Get().Jobs {
		out = append(out, s.viewJob(j, runs))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) saveJob(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		config.Job
		ClearEncryption bool `json:"clearEncryption"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	j := in.Job
	j.Name = strings.TrimSpace(j.Name)
	if j.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if j.Schedule != "" {
		if err := backup.ValidateSchedule(j.Schedule); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("schedule: %w", err))
			return
		}
	}
	if !j.All && len(j.VMIDs) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("choose at least one guest, or all guests"))
		return
	}
	if j.EncryptRecipient != "" {
		if _, err := age.ParseX25519Recipient(strings.TrimSpace(j.EncryptRecipient)); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("encryption key must be an age public key (age1…)"))
			return
		}
	}
	opts, err := backup.ValidateOptions(j.Options)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	j.Options = opts
	switch j.Mode {
	case "", "snapshot", "suspend", "stop":
	default:
		writeErr(w, http.StatusBadRequest, errors.New("mode must be snapshot, suspend or stop"))
		return
	}
	switch j.Compress {
	case "", "zstd", "gzip", "lzo", "none":
	default:
		writeErr(w, http.StatusBadRequest, errors.New("bad compression"))
		return
	}
	id := r.PathValue("id")
	var saved, prev config.Job
	err = s.Cfg.Update(func(c *config.Config) error {
		if _, ok := c.Target(j.TargetID); !ok {
			return errors.New("choose a backup target")
		}
		if id == "" {
			j.ID = config.NewID(6)
			c.Jobs = append(c.Jobs, j)
			saved = j
			return nil
		}
		for i, old := range c.Jobs {
			if old.ID == id {
				prev = old
				j.ID = id
				if j.EncryptPassphrase == "" && !in.ClearEncryption {
					j.EncryptPassphrase = old.EncryptPassphrase
				}
				if in.ClearEncryption {
					j.EncryptPassphrase, j.EncryptRecipient = "", ""
				}
				c.Jobs[i] = j
				saved = j
				return nil
			}
		}
		return errors.New("job not found")
	})
	if id == "" {
		s.audit(r, ss.User, "job.create", quoted("job", j.Name), "", err)
	} else {
		s.audit(r, ss.User, "job.update", quoted("job", j.Name), s.jobChanges(prev, saved, in.ClearEncryption), err)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Sched.Reload()
	writeJSON(w, http.StatusOK, s.viewJob(saved, s.Run.Runs()))
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PathValue("id")
	name := id
	if j, ok := s.Cfg.Get().Job(id); ok {
		name = j.Name
	}
	err := s.Cfg.Update(func(c *config.Config) error {
		for i, j := range c.Jobs {
			if j.ID == id {
				c.Jobs = append(c.Jobs[:i], c.Jobs[i+1:]...)
				return nil
			}
		}
		return errors.New("job not found")
	})
	s.audit(r, ss.User, "job.delete", quoted("job", name), "", err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Sched.Reload()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) runJob(w http.ResponseWriter, r *http.Request, ss *session) {
	j, ok := s.Cfg.Get().Job(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	id, err := s.Run.StartJob(j, s.sessionAuth(ss), "manual", ss.User)
	s.audit(r, ss.User, "job.run", quoted("job", j.Name), runRef(id), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": id})
}

// backupNow runs a one-off backup of a single guest without saving a job.
func (s *Server) backupNow(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		TargetID string                `json:"targetId"`
		VMID     int                   `json:"vmid"`
		Mode     string                `json:"mode"`
		Options  []config.VzdumpOption `json:"options"`
	}
	if err := decode(r, &in); err != nil || in.VMID == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("targetId and vmid required"))
		return
	}
	switch in.Mode {
	case "", "snapshot", "suspend", "stop":
	default:
		writeErr(w, http.StatusBadRequest, errors.New("mode must be snapshot, suspend or stop"))
		return
	}
	opts, err := backup.ValidateOptions(in.Options)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	j := config.Job{ID: "", Name: fmt.Sprintf("Backup now: %d", in.VMID), TargetID: in.TargetID, VMIDs: []int{in.VMID},
		Mode: in.Mode, Compress: "zstd", Options: opts}
	id, err := s.Run.StartJob(j, s.sessionAuth(ss), "manual", ss.User)
	s.audit(r, ss.User, "backup.now", fmt.Sprintf("guest %d", in.VMID), joinNonEmpty("to target "+s.targetName(in.TargetID), runRef(id)), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": id})
}

// sessionAuth is the logged-in user's own Proxmox ticket. Manual backups use
// it: they act as the person who clicked, and only call the API at the start
// (to list guests), well inside the ticket's two-hour life.
func (s *Server) sessionAuth(ss *session) pve.Auth {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ss.Auth
}

// restoreAuth prefers the API token: a restore calls Proxmox after the whole
// archive has downloaded, which can take longer than a ticket lasts.
func (s *Server) restoreAuth(ss *session) pve.Auth {
	if t := s.Cfg.Get().PVE.APIToken; t != "" {
		return pve.Auth{APIToken: t}
	}
	return s.sessionAuth(ss)
}

// ---- runs ----

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, s.Run.Runs())
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request, _ *session) {
	run, ok := s.Run.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("run not found"))
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// deleteRun removes one finished run from the history (not from S3).
func (s *Server) deleteRun(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PathValue("id")
	run, ok := s.Run.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("run not found"))
		return
	}
	if run.Status == "running" {
		writeErr(w, http.StatusConflict, errors.New("cancel the run before deleting it"))
		return
	}
	s.Run.Delete(func(x *backup.Run) bool { return x.ID == id })
	s.audit(r, ss.User, "history.delete", quoted("run of", run.JobName), fmt.Sprintf("%s, %s, started %s", run.ID, run.Status, run.Started.Format(time.RFC3339)), nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// deleteFailedRuns removes every failed run (status "error") from the history.
func (s *Server) deleteFailedRuns(w http.ResponseWriter, r *http.Request, ss *session) {
	n := s.Run.Delete(func(x *backup.Run) bool { return x.Status == "error" })
	s.audit(r, ss.User, "history.delete-failed", "", fmt.Sprintf("%d failed run(s) removed", n), nil)
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}

// schedulePreview shows when a cron schedule would run next, in the node's
// time zone (the scheduler runs in it too).
func (s *Server) schedulePreview(w http.ResponseWriter, r *http.Request, _ *session) {
	spec := strings.TrimSpace(r.URL.Query().Get("spec"))
	now := time.Now()
	zone, _ := now.Zone()
	res := map[string]any{"timezone": localZoneName(), "zone": zone, "next": []string{}, "labels": []string{}}
	if spec == "" {
		writeJSON(w, http.StatusOK, res)
		return
	}
	next, err := backup.NextRuns(spec, now, 3)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid schedule: " + err.Error()})
		return
	}
	out, labels := []string{}, []string{}
	for _, t := range next {
		out = append(out, t.Format(time.RFC3339))
		labels = append(labels, t.Format("Mon 2 Jan 15:04")) // in the node's zone, as the scheduler sees it
	}
	res["next"], res["labels"] = out, labels
	writeJSON(w, http.StatusOK, res)
}

// localZoneName is the node's time zone as an IANA name (e.g. Europe/London)
// when it can be found, otherwise the abbreviation (e.g. GMT).
func localZoneName() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return strings.TrimPrefix(tz, ":")
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b))
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(target, "zoneinfo/"); i >= 0 {
			return target[i+len("zoneinfo/"):]
		}
	}
	zone, _ := time.Now().Zone()
	return zone
}

func (s *Server) backupOptions(w http.ResponseWriter, r *http.Request, _ *session) {
	writeJSON(w, http.StatusOK, backup.OptionSpecs)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PathValue("id")
	object := "run " + id
	if run, ok := s.Run.Get(id); ok {
		object = quoted(run.Kind+" run of", run.JobName)
	}
	ok := s.Run.Cancel(id)
	var err error
	if !ok {
		err = errors.New("run wasn't running")
	}
	s.audit(r, ss.User, "run.cancel", object, runRef(id), err)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": ok})
}

// verify checks backups by reading them back from S3 (see backup.VerifyArchive).
func (s *Server) verify(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		TargetID   string   `json:"targetId"`
		Keys       []string `json:"keys"`
		Identity   string   `json:"identity"`
		Passphrase string   `json:"passphrase"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(in.Keys) > 500 {
		writeErr(w, http.StatusBadRequest, errors.New("check at most 500 backups at once"))
		return
	}
	id, err := s.Run.StartVerify(in.TargetID, in.Keys, backup.VerifyKey{Identity: in.Identity, Passphrase: in.Passphrase}, "manual", ss.User)
	object := fmt.Sprintf("%d backup(s)", len(in.Keys))
	if len(in.Keys) == 1 {
		object = in.Keys[0]
	}
	detail := joinNonEmpty("in target "+s.targetName(in.TargetID), runRef(id))
	if in.Identity != "" || in.Passphrase != "" {
		detail += ", with a decryption key (not stored)"
	}
	s.audit(r, ss.User, "backup.verify", object, detail, err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": id})
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request, ss *session) {
	var in backup.RestoreOptions
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id, err := s.Run.StartRestore(in, s.restoreAuth(ss), ss.User)
	s.audit(r, ss.User, "restore", in.Key, joinNonEmpty(restoreDetail(in), "from target "+s.targetName(in.TargetID), runRef(id)), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": id})
}

// genKey makes a fresh age key pair. The private half is shown once, never stored.
func (s *Server) genKey(w http.ResponseWriter, r *http.Request, ss *session) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.audit(r, ss.User, "key.generate", id.Recipient().String(), "private key shown once, not stored", nil)
	writeJSON(w, http.StatusOK, map[string]string{"publicKey": id.Recipient().String(), "privateKey": id.String()})
}

// ---- overview ----

func (s *Server) overview(w http.ResponseWriter, r *http.Request, _ *session) {
	cfg := s.Cfg.Get()
	runs := s.Run.Runs()
	type jobHealth struct {
		ID      string      `json:"id"`
		Name    string      `json:"name"`
		Enabled bool        `json:"enabled"`
		Next    *time.Time  `json:"next,omitempty"`
		LastRun *backup.Run `json:"lastRun,omitempty"`
	}
	jobs := []jobHealth{}
	for _, j := range cfg.Jobs {
		v := s.viewJob(j, runs)
		jobs = append(jobs, jobHealth{ID: j.ID, Name: j.Name, Enabled: j.Enabled, Next: v.Next, LastRun: v.LastRun})
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].Name < jobs[b].Name })

	var ok, failed, total int64
	since := time.Now().Add(-7 * 24 * time.Hour)
	for _, run := range runs {
		if run.Kind != "backup" || run.Started.Before(since) {
			continue
		}
		for _, g := range run.Guests {
			switch g.Status {
			case "ok":
				ok++
				total += g.Bytes
			case "error":
				failed++
			}
		}
	}
	recent := runs
	if len(recent) > 8 {
		recent = recent[:8]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"targets": len(cfg.Targets), "jobs": jobs, "recentRuns": recent,
		"week":        map[string]int64{"ok": ok, "failed": failed, "bytes": total},
		"hasApiToken": cfg.PVE.APIToken != "",
	})
}
