package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// ---- ISO and template library ----

// listLibrary serves GET /api/library?target=: the files in a target's
// library, each with its manifest (checksum, where it came from).
func (s *Server) listLibrary(w http.ResponseWriter, r *http.Request, _ *session) {
	st, err := s.store(r.URL.Query().Get("target"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	list, err := st.ListLibrary(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range list {
		wg.Add(1)
		go func(f *s3store.File) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if m, err := st.GetFileManifest(r.Context(), f.Key); err == nil {
				f.Manifest = m
			}
		}(&list[i])
	}
	wg.Wait()
	if list == nil {
		list = []s3store.File{}
	}
	writeJSON(w, http.StatusOK, list)
}

type nodeFile struct {
	Volid   string `json:"volid"`
	Storage string `json:"storage"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Ctime   int64  `json:"ctime"`
}

type nodeStorage struct {
	Storage string   `json:"storage"`
	Type    string   `json:"type"`
	Shared  bool     `json:"shared"`
	Kinds   []string `json:"kinds"` // which of iso, vztmpl it holds
	Avail   int64    `json:"avail"`
}

// localFiles serves GET /api/library/local?node=: the ISO images and
// container templates on a node's storages, and the storages that can take
// them, read with the person's own Proxmox rights.
func (s *Server) localFiles(w http.ResponseWriter, r *http.Request, ss *session) {
	node := r.URL.Query().Get("node")
	if node == "" {
		node = s.Cfg.Get().PVE.Node
	}
	auth := s.sessionAuth(ss)
	var storages []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Content string `json:"content"`
		Shared  int    `json:"shared"`
		Avail   int64  `json:"avail"`
	}
	if err := s.PVE.Do(r.Context(), auth, "GET", "/nodes/"+node+"/storage", url.Values{"enabled": {"1"}}, &storages); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := struct {
		Node     string        `json:"node"`
		Storages []nodeStorage `json:"storages"`
		Files    []nodeFile    `json:"files"`
	}{Node: node, Storages: []nodeStorage{}, Files: []nodeFile{}}
	seen := map[string]bool{}
	for _, st := range storages {
		ns := nodeStorage{Storage: st.Storage, Type: st.Type, Shared: st.Shared == 1, Avail: st.Avail}
		for _, k := range s3store.LibraryKinds {
			if !strings.Contains(","+st.Content+",", ","+k+",") {
				continue
			}
			ns.Kinds = append(ns.Kinds, k)
			var vols []struct {
				Volid string `json:"volid"`
				Size  int64  `json:"size"`
				Ctime int64  `json:"ctime"`
			}
			if err := s.PVE.Do(r.Context(), auth, "GET", "/nodes/"+node+"/storage/"+st.Storage+"/content", url.Values{"content": {k}}, &vols); err != nil {
				continue
			}
			for _, v := range vols {
				if seen[v.Volid] {
					continue
				}
				seen[v.Volid] = true
				_, rest, _ := strings.Cut(v.Volid, ":")
				out.Files = append(out.Files, nodeFile{Volid: v.Volid, Storage: st.Storage, Kind: k, Name: path.Base(rest), Size: v.Size, Ctime: v.Ctime})
			}
		}
		if len(ns.Kinds) > 0 {
			out.Storages = append(out.Storages, ns)
		}
	}
	sort.Slice(out.Files, func(i, j int) bool { return strings.ToLower(out.Files[i].Name) < strings.ToLower(out.Files[j].Name) })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) libraryTransfer(op string) func(http.ResponseWriter, *http.Request, *session) {
	return func(w http.ResponseWriter, r *http.Request, ss *session) {
		var in backup.LibraryRequest
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		in.Op = op
		if in.Node == "" {
			in.Node = s.Cfg.Get().PVE.Node
		}
		id, err := s.Run.StartLibrary(in, s.restoreAuth(ss), ss.User)
		var names []string
		for _, it := range in.Items {
			names = append(names, it.Name)
		}
		where := "from " + in.Node
		if op == "download" {
			where = "to " + in.Node + ":" + in.Storage
		}
		s.audit(r, ss.User, "library."+op, strings.Join(names, ", "), joinNonEmpty(where, "target "+s.targetName(in.TargetID), runRef(id)), err)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"runId": id})
	}
}

func (s *Server) deleteLibraryFile(w http.ResponseWriter, r *http.Request, ss *session) {
	q := r.URL.Query()
	st, err := s.store(q.Get("target"))
	if err == nil {
		if _, _, ok := s3store.ParseLibraryKey(q.Get("key")); !ok {
			err = errors.New("not a library file")
		} else {
			err = st.DeleteFile(r.Context(), q.Get("key"))
		}
	}
	s.audit(r, ss.User, "library.delete", q.Get("key"), "target "+s.targetName(q.Get("target")), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- host config backup ----

type hostBackupView struct {
	config.HostBackup
	HasPassphrase bool           `json:"hasPassphrase"`
	Next          *time.Time     `json:"next,omitempty"`
	Paths         []string       `json:"paths"` // always included
	Nodes         []string       `json:"nodes"`
	NoAgent       []string       `json:"noAgent"`
	Copies        []s3store.File `json:"copies"`
	CopiesError   string         `json:"copiesError,omitempty"`
	HasAPIToken   bool           `json:"hasApiToken"`
}

func (s *Server) getHostBackup(w http.ResponseWriter, r *http.Request, ss *session) {
	c := s.Cfg.Get()
	v := hostBackupView{HostBackup: c.HostBackup, HasPassphrase: c.HostBackup.EncryptPassphrase != "", Paths: backup.HostPaths,
		Copies: []s3store.File{}, HasAPIToken: c.PVE.APIToken != ""}
	v.EncryptPassphrase = ""
	if s.Sched != nil && c.HostBackup.Enabled {
		v.Next = s.Sched.Next(backup.HostBackupID)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	v.Nodes, v.NoAgent, _ = s.Run.HostNodes(ctx, s.sessionAuth(ss))
	if v.NoAgent == nil {
		v.NoAgent = []string{}
	}
	if c.HostBackup.TargetID != "" {
		if st, err := s.store(c.HostBackup.TargetID); err != nil {
			v.CopiesError = err.Error()
		} else if list, err := st.ListHosts(ctx, ""); err != nil {
			v.CopiesError = err.Error()
		} else if list != nil {
			v.Copies = list
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putHostBackup(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		config.HostBackup
		ClearEncryption bool `json:"clearEncryption"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	hb := in.HostBackup
	old := s.Cfg.Get().HostBackup
	hb.Schedule = strings.TrimSpace(hb.Schedule)
	hb.EncryptRecipient = strings.TrimSpace(hb.EncryptRecipient)
	if hb.EncryptPassphrase == "" && hb.EncryptRecipient == "" && !in.ClearEncryption {
		hb.EncryptPassphrase = old.EncryptPassphrase // unchanged: the form never sees it
	}
	var paths []string
	for _, p := range hb.ExtraPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) || filepath.Clean(p) == "/" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("%q: extra paths must be absolute, and not / itself", p))
			return
		}
		paths = append(paths, filepath.Clean(p))
	}
	hb.ExtraPaths = paths
	var err error
	switch {
	case hb.Enabled && hb.TargetID == "":
		err = errors.New("choose an S3 target")
	case hb.TargetID != "":
		if _, ok := s.Cfg.Get().Target(hb.TargetID); !ok {
			err = errors.New("target not found")
		}
	}
	if err == nil && hb.Schedule != "" {
		err = backup.ValidateSchedule(hb.Schedule)
	}
	if err == nil && (hb.Keep < 1 || hb.Keep > 365) {
		err = errors.New("keep between 1 and 365 copies per node")
	}
	if err == nil && hb.EncryptRecipient != "" {
		if _, e := age.ParseX25519Recipient(hb.EncryptRecipient); e != nil {
			err = fmt.Errorf("encryption key: %w", e)
		}
		hb.EncryptPassphrase = ""
	}
	if err == nil && hb.Enabled && hb.EncryptRecipient == "" && hb.EncryptPassphrase == "" {
		err = errors.New("host config copies hold secrets (/etc/pve/priv, SSH host keys), so set an age public key or a passphrase")
	}
	if err == nil {
		err = s.Cfg.Update(func(c *config.Config) error { c.HostBackup = hb; return nil })
	}
	if err == nil && s.Sched != nil {
		s.Sched.Reload()
	}
	detail := "off"
	if hb.Enabled {
		detail = joinNonEmpty("on", "schedule "+hb.Schedule, fmt.Sprintf("keep %d", hb.Keep), "target "+s.targetName(hb.TargetID))
	}
	s.audit(r, ss.User, "hostconfig.settings", "", detail, err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.getHostBackup(w, r, ss)
}

func (s *Server) runHostBackup(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Node string `json:"node"`
	}
	_ = decode(r, &in)
	var nodes []string
	if in.Node != "" {
		nodes = []string{in.Node}
	}
	id, err := s.Run.StartHostBackup(nodes, s.restoreAuth(ss), "manual", ss.User)
	what := "every node"
	if in.Node != "" {
		what = in.Node
	}
	s.audit(r, ss.User, "hostconfig.run", what, runRef(id), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runId": id})
}

// downloadHostCopy streams a copy as it is in the bucket (still encrypted).
func (s *Server) downloadHostCopy(w http.ResponseWriter, r *http.Request, ss *session) {
	key := r.URL.Query().Get("key")
	f, ok := s3store.ParseHostKey(key)
	var err error
	if !ok {
		err = errors.New("not a host config copy")
	}
	var st *s3store.Store
	if err == nil {
		st, err = s.store(s.Cfg.Get().HostBackup.TargetID)
	}
	var obj io.ReadCloser
	var size int64
	if err == nil {
		obj, size, err = st.Open(r.Context(), key)
	}
	s.audit(r, ss.User, "hostconfig.download", key, "", err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	defer obj.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+f.Name+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(size))
	_, _ = io.Copy(w, obj)
}

func (s *Server) deleteHostCopy(w http.ResponseWriter, r *http.Request, ss *session) {
	key := r.URL.Query().Get("key")
	var err error
	if _, ok := s3store.ParseHostKey(key); !ok {
		err = errors.New("not a host config copy")
	}
	var st *s3store.Store
	if err == nil {
		st, err = s.store(s.Cfg.Get().HostBackup.TargetID)
	}
	if err == nil {
		err = st.DeleteFile(r.Context(), key)
	}
	s.audit(r, ss.User, "hostconfig.delete", key, "", err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
