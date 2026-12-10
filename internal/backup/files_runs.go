package backup

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// LibraryItem is one file to move: for uploads, a file in a node's storage;
// for downloads, a library file by kind and name.
type LibraryItem struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Storage string `json:"storage,omitempty"` // uploads: where the file is
}

// LibraryRequest moves files between one node and a target's library.
type LibraryRequest struct {
	TargetID string        `json:"targetId"`
	Op       string        `json:"op"` // upload | download
	Node     string        `json:"node"`
	Items    []LibraryItem `json:"items"`
	// Storage is where downloads go on the node.
	Storage   string `json:"storage,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// StartLibrary uploads files to the library, or sends library files to a
// node, one after another, as a run in the history.
func (r *Runner) StartLibrary(req LibraryRequest, auth pve.Auth, user string) (string, error) {
	cfg := r.Cfg.Get()
	target, ok := cfg.Target(req.TargetID)
	if !ok {
		return "", errors.New("target not found")
	}
	if req.Op != "upload" && req.Op != "download" {
		return "", fmt.Errorf("unknown operation %q", req.Op)
	}
	if len(req.Items) == 0 {
		return "", errors.New("pick at least one file")
	}
	if req.Op == "download" && req.Storage == "" {
		return "", errors.New("pick a storage on the node")
	}
	for _, it := range req.Items {
		if _, err := s3store.LibraryKey(it.Kind, it.Name); err != nil {
			return "", err
		}
		if req.Op == "upload" && it.Storage == "" {
			return "", fmt.Errorf("%s: which storage is it on?", it.Name)
		}
	}
	ex := r.executor(req.Node)
	if ex == nil {
		return "", noPylonError(req.Node)
	}
	store, err := s3store.New(target)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("Upload %d file(s) to the library", len(req.Items))
	if len(req.Items) == 1 {
		name = "Upload " + req.Items[0].Name + " to the library"
	}
	if req.Op == "download" {
		name = fmt.Sprintf("Send %d library file(s) to %s", len(req.Items), req.Node)
		if len(req.Items) == 1 {
			name = "Send " + req.Items[0].Name + " to " + req.Node
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "library", JobName: name, TargetID: target.ID, Trigger: "manual", User: user,
		Started: time.Now(), Status: "running", cancel: cancel}
	for _, it := range req.Items {
		key, _ := s3store.LibraryKey(it.Kind, it.Name)
		run.Guests = append(run.Guests, &GuestResult{Type: it.Kind, Name: it.Name, Node: req.Node, Status: "queued", Key: key})
	}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		for i, it := range req.Items {
			gr := run.Guests[i]
			if ctx.Err() != nil {
				run.update(func() { gr.Status, gr.Error = "skipped", "cancelled" })
				continue
			}
			run.update(func() { gr.Status = "running" })
			spec := LibrarySpec{Op: req.Op, Node: req.Node, Target: target, Kind: it.Kind, Name: it.Name, Storage: it.Storage,
				Overwrite: req.Overwrite, Auth: auth}
			if req.Op == "download" {
				spec.Storage = req.Storage
				if m, err := store.GetFileManifest(ctx, gr.Key); err == nil {
					spec.SHA256 = m.SHA256
				}
			}
			start := time.Now()
			res, err := ex.Library(ctx, spec, runEvents{run, gr})
			run.update(func() {
				gr.Duration = time.Since(start).Seconds()
				gr.Bytes = max(res.Bytes, gr.bytes.Load())
				if err != nil {
					gr.Status, gr.Error = "error", err.Error()
				} else {
					gr.Status = "ok"
				}
			})
			if err != nil {
				run.logf("ERROR %s: %v", it.Name, err)
			}
		}
	}()
	return run.ID, nil
}

// HostNodes are the nodes a host config copy can be taken on: online nodes
// with Pylon (this one, or one with a paired agent).
func (r *Runner) HostNodes(ctx context.Context, auth pve.Auth) (with, without []string, err error) {
	self := r.Cfg.Get().PVE.Node
	res, err := r.PVE.Resources(ctx, auth, "node")
	if err != nil {
		return []string{self}, nil, err
	}
	for _, n := range res {
		if n.Type != "node" {
			continue
		}
		if r.executor(n.Node) != nil {
			with = append(with, n.Node)
		} else {
			without = append(without, n.Node)
		}
	}
	if len(with) == 0 {
		with = []string{self}
	}
	sort.Strings(with)
	sort.Strings(without)
	return with, without, nil
}

// StartHostBackup takes a copy of each node's configuration (all nodes with
// Pylon when nodes is empty) in parallel, then keeps the newest hb.Keep of
// each node.
func (r *Runner) StartHostBackup(nodes []string, auth pve.Auth, trigger, user string) (string, error) {
	cfg := r.Cfg.Get()
	hb := cfg.HostBackup
	target, ok := cfg.Target(hb.TargetID)
	if !ok {
		return "", errors.New("host config backup: choose a backup target first")
	}
	if hb.EncryptRecipient == "" && hb.EncryptPassphrase == "" {
		return "", errors.New("host config backup: set an encryption key first; the copies hold secrets")
	}
	store, err := s3store.New(target)
	if err != nil {
		return "", err
	}
	var without []string
	if len(nodes) == 0 {
		ctx, c := context.WithTimeout(context.Background(), 15*time.Second)
		nodes, without, _ = r.HostNodes(ctx, auth)
		c()
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "host", JobName: "Host config", TargetID: target.ID, Trigger: trigger, User: user,
		Started: time.Now(), Status: "running", cancel: cancel}
	for _, n := range nodes {
		run.Guests = append(run.Guests, &GuestResult{Type: "host", Name: n, Node: n, Status: "queued"})
	}
	for _, n := range without {
		run.Guests = append(run.Guests, &GuestResult{Type: "host", Name: n, Node: n, Status: "skipped", Error: "no Pylon agent on this node"})
	}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		var wg sync.WaitGroup
		for _, gr := range run.Guests {
			if gr.Status == "skipped" {
				continue
			}
			wg.Add(1)
			go func(gr *GuestResult) {
				defer wg.Done()
				run.update(func() { gr.Status = "running" })
				start := time.Now()
				ex := r.executor(gr.Node)
				var res HostResult
				var err error
				if ex == nil {
					err = noPylonError(gr.Node)
				} else {
					res, err = ex.HostConfig(ctx, HostSpec{Node: gr.Node, Target: target, EncryptRecipient: hb.EncryptRecipient,
						EncryptPassphrase: hb.EncryptPassphrase, ExtraPaths: hb.ExtraPaths}, runEvents{run, gr})
				}
				run.update(func() {
					gr.Duration = time.Since(start).Seconds()
					gr.Bytes = max(res.Bytes, gr.bytes.Load())
					gr.Key = res.Key
					if err != nil {
						gr.Status, gr.Error = "error", err.Error()
					} else {
						gr.Status = "ok"
						gr.Note = fmt.Sprintf("%d files", res.Files)
					}
				})
				if err != nil {
					run.logf("ERROR %s: %v", gr.Node, err)
					return
				}
				n := r.pruneHosts(ctx, run, store, gr.Node, hb.Keep)
				run.update(func() { gr.Pruned = n })
			}(gr)
		}
		wg.Wait()
	}()
	return run.ID, nil
}

// pruneHosts keeps the newest keep copies of node's config.
func (r *Runner) pruneHosts(ctx context.Context, run *Run, store *s3store.Store, node string, keep int) int {
	if keep < 1 {
		keep = 1
	}
	list, err := store.ListHosts(ctx, node)
	if err != nil {
		run.logf("prune %s: cannot list host copies: %v", node, err)
		return 0
	}
	n := 0
	for i, f := range list {
		if i < keep {
			continue
		}
		if err := store.DeleteFile(ctx, f.Key); err != nil {
			run.logf("prune %s: %v", f.Key, err)
			continue
		}
		run.logf("  pruned %s", f.Key)
		n++
	}
	return n
}
