package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/errlog"
	"github.com/pylon-ve/pylon/internal/updates"
)

type nodeVersion struct {
	Node    string `json:"node"`
	Role    string `json:"role"` // hub | agent
	Version string `json:"version,omitempty"`
	Behind  bool   `json:"behind"` // an older release than the latest
}

// getUpdates: this Pylon's version, the latest release, and what the
// node's updater did last. Any signed-in person may see it.
func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request, _ *session) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.updateStatus(ctx, r.URL.Query().Get("refresh") == "1"))
}

func (s *Server) updateStatus(ctx context.Context, refresh bool) map[string]any {
	cur := backup.Version
	res := map[string]any{"current": cur, "release": updates.IsRelease(cur)}
	if s.Updates != nil {
		latest, checked, err := s.Updates.Latest(ctx, refresh)
		if latest != nil {
			res["latest"] = latest
			res["updateAvailable"] = updates.Newer(cur, latest.Tag)
		}
		if !checked.IsZero() {
			res["checked"] = checked
		}
		if err != nil {
			res["latestError"] = err.Error()
		}
	}
	if st := updates.ReadState(s.DataDir); st != nil {
		res["lastRun"] = st
		s.noteUpdateState(st)
	}
	if f := updates.Failed(s.DataDir); f != "" {
		res["failed"] = f
	}
	res["backups"] = updates.ListBackups(s.DataDir)
	res["versions"] = s.keptVersions()
	if h := updates.Hold(s.DataDir); h != "" {
		res["hold"] = h
	}
	if p := updates.ReadProgress(s.DataDir); p != nil {
		res["progress"] = p
	}
	managed := s.Systemd != nil && s.Systemd.Managed(ctx)
	res["managed"] = managed
	if managed {
		res["autoUpdate"] = s.Systemd.TimerEnabled(ctx)
		res["running"] = s.Systemd.Running(ctx)
		if t := s.Systemd.NextRun(ctx); t != nil {
			res["nextRun"] = t
		}
		w := s.Systemd.When()
		res["when"] = map[string]string{"time": w.Time, "zone": w.Zone, "describe": w.Describe(), "nodeZone": localZoneName()}
	}
	// Every node's version, so agents left behind show up.
	var latestTag string
	if l, ok := res["latest"].(*updates.Release); ok {
		latestTag = l.Tag
	}
	nodes := []nodeVersion{{Node: s.Cfg.Get().PVE.Node, Role: "hub", Version: cur, Behind: updates.Newer(cur, latestTag)}}
	if s.Hub != nil {
		for _, a := range s.Hub.Agents() {
			nodes = append(nodes, nodeVersion{Node: a.Node, Role: "agent", Version: a.Version, Behind: updates.Newer(a.Version, latestTag)})
		}
	}
	sort.SliceStable(nodes[1:], func(i, j int) bool { return nodes[1+i].Node < nodes[1+j].Node })
	res["nodes"] = nodes
	return res
}

func (s *Server) runUpdate(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Force bool `json:"force"`
	}
	_ = decode(r, &in)
	ctx := r.Context()
	var err error
	switch {
	case s.Systemd == nil || !s.Systemd.Managed(ctx):
		err = errors.New("this Pylon wasn't installed with install.sh, so it has no updater to run")
	case s.Systemd.Running(ctx):
		err = errors.New("an update is already running")
	default:
		err = s.Systemd.Start(ctx, in.Force)
	}
	detail := "update started"
	if in.Force {
		detail = "update started with --force"
	}
	s.audit(r, ss.User, "update.run", backup.Version, detail, err)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) setAutoUpdate(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var err error
	if s.Systemd == nil || !s.Systemd.Managed(r.Context()) {
		err = errors.New("this Pylon wasn't installed with install.sh, so it has no update timer")
	} else {
		err = s.Systemd.SetTimer(r.Context(), in.Enabled)
	}
	s.audit(r, ss.User, "update.auto", "", map[bool]string{true: "automatic updates on", false: "automatic updates off"}[in.Enabled], err)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// keptVersion is a version kept on this node, and whether Pylon can go back to it.
type keptVersion struct {
	updates.Version
	CanGoBack bool   `json:"canGoBack"`
	Why       string `json:"why,omitempty"` // why not
}

func (s *Server) keptVersions() []keptVersion {
	needs, why := s.Cfg.Get().Needs()
	out := []keptVersion{}
	for _, v := range updates.ListVersions(s.DataDir, backup.Version) {
		k := keptVersion{Version: v, CanGoBack: true}
		if v.Schema < needs {
			k.CanGoBack, k.Why = false, v.Version+" can't read this Pylon's settings: "+why
		}
		out = append(out, k)
	}
	return out
}

// goBack starts going back to a kept version, as user. It refuses a version
// that can't read the settings as they are now.
func (s *Server) goBack(ctx context.Context, version string) error {
	switch {
	case s.Systemd == nil || !s.Systemd.Managed(ctx):
		return errors.New("this Pylon wasn't installed with install.sh, so it has no updater to run")
	case s.Systemd.Running(ctx):
		return errors.New("an update is already running")
	}
	for _, v := range s.keptVersions() {
		if v.Version.Version == version {
			if !v.CanGoBack {
				return errors.New(v.Why)
			}
			return s.Systemd.Rollback(ctx, version)
		}
	}
	return fmt.Errorf("%s isn't kept on this node", version)
}

// rollbackUpdate: POST /api/updates/rollback {version}, "Go back to this version".
func (s *Server) rollbackUpdate(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Version string `json:"version"`
	}
	if err := decode(r, &in); err != nil || in.Version == "" {
		writeErr(w, http.StatusBadRequest, errors.New("which version?"))
		return
	}
	err := s.goBack(r.Context(), in.Version)
	s.audit(r, ss.User, "update.rollback", backup.Version, "going back to "+in.Version, err)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// resumeUpdates: POST /api/updates/resume, after going back.
func (s *Server) resumeUpdates(w http.ResponseWriter, r *http.Request, ss *session) {
	var err error
	if s.Systemd == nil || !s.Systemd.Managed(r.Context()) {
		err = errors.New("this Pylon wasn't installed with install.sh, so it has no update timer")
	} else {
		err = s.Systemd.Resume(r.Context(), s.DataDir)
	}
	s.audit(r, ss.User, "update.auto", "", "automatic updates resumed after going back", err)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// setUpdateTime: PUT /api/updates/schedule {time, zone}.
func (s *Server) setUpdateTime(w http.ResponseWriter, r *http.Request, ss *session) {
	var in updates.When
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Zone == localZoneName() {
		in.Zone = "" // the node's own zone: follow it if it changes
	}
	var err error
	detail := in.Describe()
	if s.Systemd == nil || !s.Systemd.Managed(r.Context()) {
		err = errors.New("this Pylon wasn't installed with install.sh, so it has no update timer")
	} else {
		detail = s.Systemd.When().Describe() + " → " + detail
		if err = s.Systemd.SetWhen(r.Context(), in); err == nil {
			d := in.Describe()
			s.kbRemember("preference", "Pylon's automatic updates should run "+strings.ToLower(d[:1])+d[1:]+".", "updates")
		}
	}
	s.audit(r, ss.User, "update.time", "", detail, err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// updateProgress: GET /api/updates/progress, polled while an update runs.
func (s *Server) updateProgress(w http.ResponseWriter, r *http.Request, _ *session) {
	res := map[string]any{"version": backup.Version}
	if p := updates.ReadProgress(s.DataDir); p != nil {
		res["progress"] = p
	}
	if s.Systemd != nil {
		res["running"] = s.Systemd.Running(r.Context())
	}
	writeJSON(w, http.StatusOK, res)
}

// noteUpdateState puts a failed or rolled-back update in the error log, once.
func (s *Server) noteUpdateState(st *updates.State) {
	if st.Result != "error" && st.Result != "rolled-back" {
		return
	}
	s.mu.Lock()
	seen := !st.Time.After(s.lastUpdateErr)
	if !seen {
		s.lastUpdateErr = st.Time
	}
	s.mu.Unlock()
	if !seen && s.Errors != nil {
		s.Errors.Record(errlog.Entry{Source: errlog.Job, Where: "Pylon update", Message: st.Message, Time: st.Time,
			Detail: st.Result + ", " + st.Current + " → " + st.Latest})
	}
}

// downloadUpdateBackup: GET /api/updates/backups/{name}, a copy of Pylon's
// data taken before an update. It holds the secret key, so it's for admins.
func (s *Server) downloadUpdateBackup(w http.ResponseWriter, r *http.Request, ss *session) {
	name := r.PathValue("name")
	p := updates.BackupPath(s.DataDir, name)
	f, err := os.Open(p)
	if p == "" || err != nil {
		writeErr(w, http.StatusNotFound, errors.New("no such backup"))
		return
	}
	defer f.Close()
	s.audit(r, ss.User, "update.backup.download", name, "", nil)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, f)
}
