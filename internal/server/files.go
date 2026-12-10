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
	"github.com/pylon-ve/pylon/internal/pve"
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
	Shared  bool   `json:"shared"`
}

type nodeStorage struct {
	Storage string   `json:"storage"`
	Type    string   `json:"type"`
	Shared  bool     `json:"shared"`
	Kinds   []string `json:"kinds"` // which of iso, vztmpl it holds
	Avail   int64    `json:"avail"`
}

type nodeFiles struct {
	Node     string        `json:"node"`
	Storages []nodeStorage `json:"storages"`
	Files    []nodeFile    `json:"files"`
}

// nodeFilesOf lists the ISO images and container templates on a node's
// storages, and the storages that can take them, with auth's Proxmox rights.
func (s *Server) nodeFilesOf(ctx context.Context, auth pve.Auth, node string) (nodeFiles, error) {
	var storages []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Content string `json:"content"`
		Shared  int    `json:"shared"`
		Avail   int64  `json:"avail"`
	}
	out := nodeFiles{Node: node, Storages: []nodeStorage{}, Files: []nodeFile{}}
	if err := s.PVE.Do(ctx, auth, "GET", "/nodes/"+node+"/storage", url.Values{"enabled": {"1"}}, &storages); err != nil {
		return out, err
	}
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
			if err := s.PVE.Do(ctx, auth, "GET", "/nodes/"+node+"/storage/"+st.Storage+"/content", url.Values{"content": {k}}, &vols); err != nil {
				continue
			}
			for _, v := range vols {
				if seen[v.Volid] {
					continue
				}
				seen[v.Volid] = true
				_, rest, _ := strings.Cut(v.Volid, ":")
				out.Files = append(out.Files, nodeFile{Volid: v.Volid, Storage: st.Storage, Kind: k, Name: path.Base(rest), Size: v.Size,
					Ctime: v.Ctime, Shared: st.Shared == 1})
			}
		}
		if len(ns.Kinds) > 0 {
			out.Storages = append(out.Storages, ns)
		}
	}
	sort.Slice(out.Files, func(i, j int) bool { return strings.ToLower(out.Files[i].Name) < strings.ToLower(out.Files[j].Name) })
	return out, nil
}

// localFiles serves GET /api/library/local?node=, read with the person's
// own Proxmox rights.
func (s *Server) localFiles(w http.ResponseWriter, r *http.Request, ss *session) {
	node := r.URL.Query().Get("node")
	if node == "" {
		node = s.Cfg.Get().PVE.Node
	}
	out, err := s.nodeFilesOf(r.Context(), s.sessionAuth(ss), node)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// onlineNodes are the cluster's online nodes, sorted.
func (s *Server) onlineNodes(ctx context.Context, auth pve.Auth) ([]string, error) {
	res, err := s.PVE.Resources(ctx, auth, "node")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range res {
		if n.Type == "node" && n.Status == "online" {
			out = append(out, n.Node)
		}
	}
	sort.Strings(out)
	return out, nil
}

// allNodeFiles lists every online node's ISO images and templates at once.
func (s *Server) allNodeFiles(ctx context.Context, auth pve.Auth) (map[string]nodeFiles, error) {
	nodes, err := s.onlineNodes(ctx, auth)
	if err != nil {
		return nil, err
	}
	out := map[string]nodeFiles{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			if f, err := s.nodeFilesOf(ctx, auth, n); err == nil {
				mu.Lock()
				out[n] = f
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()
	return out, nil
}

// placement is where a library file can be used: a storage on a node.
type placement struct {
	Node    string `json:"node"`
	Storage string `json:"storage"`
	Shared  bool   `json:"shared"`
	Size    int64  `json:"size"`
}

// libraryWhere serves GET /api/library/where: for each kind/name, the nodes
// that can use a copy of it and on which storage. A file on shared storage
// counts for every node that has that storage.
func (s *Server) libraryWhere(w http.ResponseWriter, r *http.Request, ss *session) {
	all, err := s.allNodeFiles(r.Context(), s.sessionAuth(ss))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	nodes := make([]string, 0, len(all))
	where := map[string][]placement{}
	for n, nf := range all {
		nodes = append(nodes, n)
		for _, f := range nf.Files {
			k := f.Kind + "/" + f.Name
			where[k] = append(where[k], placement{Node: n, Storage: f.Storage, Shared: f.Shared, Size: f.Size})
		}
	}
	sort.Strings(nodes)
	for _, list := range where {
		sort.Slice(list, func(i, j int) bool { return list[i].Node+list[i].Storage < list[j].Node+list[j].Storage })
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "where": where})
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
		err = errors.New("choose a backup target")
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

// ---- one shared copy instead of one per node ----

func (s *Server) hasPylon(node string) bool {
	if node == s.Cfg.Get().PVE.Node {
		return true
	}
	return s.Hub != nil && s.Hub.Executor(node) != nil
}

// sharePlan is one transfer of the plan: files to one storage via one node.
type sharePlan struct {
	Node    string   `json:"node"`    // whose Pylon downloads
	Storage string   `json:"storage"` // where to
	Shared  bool     `json:"shared"`
	Names   []string `json:"names"`
	Covers  []string `json:"covers"` // nodes that can use the files afterwards
	RunID   string   `json:"runId,omitempty"`
	Error   string   `json:"error,omitempty"`

	items []backup.LibraryItem
}

type shareSkip struct {
	Name string `json:"name"`
	Node string `json:"node,omitempty"`
	Why  string `json:"why"`
}

// shareLibrary serves POST /api/library/share: make library files usable on
// every online node with as few copies as possible. A shared storage that
// the nodes have in common gets one copy for all of them; only nodes left
// over get their own. Nodes that can already see a copy are left alone.
// With dryRun it only returns the plan.
func (s *Server) shareLibrary(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		TargetID string               `json:"targetId"`
		Items    []backup.LibraryItem `json:"items"`
		DryRun   bool                 `json:"dryRun"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if _, ok := s.Cfg.Get().Target(in.TargetID); !ok {
		writeErr(w, http.StatusBadRequest, errors.New("target not found"))
		return
	}
	all, err := s.allNodeFiles(r.Context(), s.sessionAuth(ss))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	nodes := make([]string, 0, len(all))
	for n := range all {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	self := s.Cfg.Get().PVE.Node

	plans := map[string]*sharePlan{} // node|storage
	var order []string
	add := func(via, storage string, shared bool, it backup.LibraryItem, covers []string) {
		k := via + "|" + storage
		p := plans[k]
		if p == nil {
			p = &sharePlan{Node: via, Storage: storage, Shared: shared}
			plans[k] = p
			order = append(order, k)
		}
		p.Names = append(p.Names, it.Name)
		p.items = append(p.items, it)
		for _, c := range covers {
			if !contains(p.Covers, c) {
				p.Covers = append(p.Covers, c)
			}
		}
	}
	skips := []shareSkip{}
	for _, it := range in.Items {
		if _, err := s3store.LibraryKey(it.Kind, it.Name); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		// Which nodes still need it?
		var need []string
		for _, n := range nodes {
			has := false
			for _, f := range all[n].Files {
				if f.Kind == it.Kind && f.Name == it.Name {
					has = true
				}
			}
			if !has {
				need = append(need, n)
			}
		}
		if len(need) == 0 {
			skips = append(skips, shareSkip{Name: it.Name, Why: "every node can already use it"})
			continue
		}
		// The shared storage (holding this kind) that the most needy nodes have.
		reach := map[string][]string{}
		for _, n := range need {
			for _, st := range all[n].Storages {
				if st.Shared && contains(st.Kinds, it.Kind) {
					reach[st.Storage] = append(reach[st.Storage], n)
				}
			}
		}
		best := ""
		for st, ns := range reach {
			if best == "" || len(ns) > len(reach[best]) || (len(ns) == len(reach[best]) && st < best) {
				best = st
			}
		}
		covered := map[string]bool{}
		if best != "" {
			// Download through a node that has Pylon and sees the storage
			// (this Pylon's own node first).
			via := ""
			for _, n := range append([]string{self}, reach[best]...) {
				if contains(reach[best], n) && s.hasPylon(n) {
					via = n
					break
				}
			}
			if via == "" {
				for _, n := range nodes {
					for _, st := range all[n].Storages {
						if st.Storage == best && s.hasPylon(n) && via == "" {
							via = n
						}
					}
				}
			}
			if via != "" {
				add(via, best, true, it, reach[best])
				for _, n := range reach[best] {
					covered[n] = true
				}
			}
		}
		for _, n := range need {
			if covered[n] {
				continue
			}
			if !s.hasPylon(n) {
				skips = append(skips, shareSkip{Name: it.Name, Node: n, Why: "no shared storage reaches it and it has no Pylon agent"})
				continue
			}
			local := ""
			for _, st := range all[n].Storages {
				if !st.Shared && contains(st.Kinds, it.Kind) {
					local = st.Storage
					break
				}
			}
			if local == "" {
				skips = append(skips, shareSkip{Name: it.Name, Node: n, Why: "no storage on it takes " + it.Kind})
				continue
			}
			add(n, local, false, it, []string{n})
		}
	}
	out := []*sharePlan{}
	for _, k := range order {
		p := plans[k]
		sort.Strings(p.Covers)
		if !in.DryRun {
			id, err := s.Run.StartLibrary(backup.LibraryRequest{TargetID: in.TargetID, Op: "download", Node: p.Node, Storage: p.Storage, Items: p.items},
				s.restoreAuth(ss), ss.User)
			p.RunID = id
			if err != nil {
				p.Error = err.Error()
			}
			s.audit(r, ss.User, "library.download", strings.Join(p.Names, ", "),
				joinNonEmpty("to "+p.Node+":"+p.Storage, "for "+strings.Join(p.Covers, ", "), "target "+s.targetName(in.TargetID), runRef(id)), err)
		}
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "plan": out, "skipped": skips})
}

type dupe struct {
	Volid  string `json:"volid"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Shared string `json:"shared"` // the shared copy it duplicates
	Used   string `json:"used,omitempty"`
	Error  string `json:"error,omitempty"`
	Done   bool   `json:"done"`
}

// dedupeNode serves POST /api/library/dedupe: find (and with apply,
// delete) local copies of ISO images and templates on a node when the same
// file (name and size) is on a shared storage the node has. An ISO still
// attached to a guest on the node is kept.
func (s *Server) dedupeNode(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Node  string `json:"node"`
		Apply bool   `json:"apply"` // false: only list them
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Node == "" {
		in.Node = s.Cfg.Get().PVE.Node
	}
	ctx := r.Context()
	auth := s.sessionAuth(ss)
	nf, err := s.nodeFilesOf(ctx, auth, in.Node)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	shared := map[string]nodeFile{}
	for _, f := range nf.Files {
		if f.Shared {
			shared[f.Kind+"/"+f.Name] = f
		}
	}
	used := s.attachedISOs(ctx, auth, in.Node)
	out := []dupe{}
	var freed int64
	for _, f := range nf.Files {
		sh, ok := shared[f.Kind+"/"+f.Name]
		if f.Shared || !ok || sh.Size != f.Size {
			continue
		}
		d := dupe{Volid: f.Volid, Kind: f.Kind, Name: f.Name, Size: f.Size, Shared: sh.Volid, Used: used[f.Volid]}
		if d.Used == "" && in.Apply {
			var res any
			if err := s.PVE.Do(ctx, auth, "DELETE", "/nodes/"+in.Node+"/storage/"+f.Storage+"/content/"+url.PathEscape(f.Volid), nil, &res); err != nil {
				d.Error = err.Error()
			} else {
				if upid, ok := res.(string); ok && strings.HasPrefix(upid, "UPID:") {
					_ = s.PVE.WaitTask(ctx, auth, in.Node, upid)
				}
				d.Done = true
				freed += f.Size
			}
		}
		out = append(out, d)
	}
	if in.Apply {
		n := 0
		for _, d := range out {
			if d.Done {
				n++
			}
		}
		s.audit(r, ss.User, "library.dedupe", in.Node, fmt.Sprintf("removed %d local duplicate(s), freed %s", n, backup.HumanBytes(freed)), nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"node": in.Node, "duplicates": out, "freed": freed})
}

// attachedISOs maps ISO volume ids attached as CD drives to a guest on node
// to that guest ("VM 101").
func (s *Server) attachedISOs(ctx context.Context, auth pve.Auth, node string) map[string]string {
	out := map[string]string{}
	res, err := s.PVE.Resources(ctx, auth, "vm")
	if err != nil {
		return out
	}
	for _, g := range res {
		if g.Node != node || g.Type != "qemu" {
			continue
		}
		var cfg map[string]any
		if s.PVE.Do(ctx, auth, "GET", fmt.Sprintf("/nodes/%s/qemu/%d/config", node, g.VMID), nil, &cfg) != nil {
			continue
		}
		for _, v := range cfg {
			str, ok := v.(string)
			if !ok || !strings.Contains(str, ":iso/") {
				continue
			}
			vol, _, _ := strings.Cut(str, ",")
			out[vol] = fmt.Sprintf("VM %d", g.VMID)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
