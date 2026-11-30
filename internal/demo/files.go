package demo

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// storageDir is where a demo storage keeps its files, as node sees it.
func (p *PVE) storageDir(node, storage string) string {
	if p.FilesDir == "" {
		return ""
	}
	for _, s := range p.resources("storage") {
		if s["storage"] == storage && s["node"] == node && s["plugintype"] != "zfspool" && s["plugintype"] != "lvmthin" {
			if s["shared"] == 1 {
				return filepath.Join(p.FilesDir, "shared", storage)
			}
			return filepath.Join(p.FilesDir, node, storage)
		}
	}
	return ""
}

// storageConfig serves GET /storage/<id> (path is per node for local storage).
func (p *PVE) storageConfig(w http.ResponseWriter, self, storage string) {
	for _, s := range p.resources("storage") {
		if s["storage"] == storage {
			out := map[string]any{"storage": storage, "type": s["plugintype"], "content": s["content"], "shared": s["shared"]}
			if d := p.storageDir(self, storage); d != "" {
				out["path"] = d
			}
			data(w, out)
			return
		}
	}
	w.WriteHeader(500)
	data(w, nil)
}

var contentSub = map[string]string{"iso": "template/iso", "vztmpl": "template/cache"}

// files lists the ISO images or templates on disk, like Proxmox does.
func (p *PVE) files(node, storage, content string) []map[string]any {
	out := []map[string]any{}
	dir := p.storageDir(node, storage)
	if dir == "" {
		return out
	}
	entries, _ := os.ReadDir(filepath.Join(dir, contentSub[content]))
	for _, e := range entries {
		n := e.Name()
		ok := content == "iso" && (strings.HasSuffix(n, ".iso") || strings.HasSuffix(n, ".img")) ||
			content == "vztmpl" && (strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tar.xz") || strings.HasSuffix(n, ".tar.zst"))
		if !ok || strings.HasPrefix(n, ".") || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		sub := "iso"
		if content == "vztmpl" {
			sub = "vztmpl"
		}
		out = append(out, map[string]any{"volid": storage + ":" + sub + "/" + n, "content": content, "format": content,
			"size": info.Size(), "ctime": info.ModTime().Unix()})
	}
	return out
}

// SeedFiles puts a few ISO images and container templates (small stand-ins)
// on the demo's storages, unless they're already there.
func SeedFiles(dir string) {
	if _, err := os.Stat(dir); err == nil {
		return
	}
	put := func(rel string, size int, age time.Duration) {
		path := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(i*7 + len(rel))
		}
		if os.WriteFile(path, b, 0o644) == nil {
			t := time.Now().Add(-age)
			_ = os.Chtimes(path, t, t)
		}
	}
	day := 24 * time.Hour
	put("pve1/local/template/iso/debian-13.2.0-amd64-netinst.iso", 6<<20, 20*day)
	put("pve1/local/template/iso/ubuntu-24.04.3-live-server-amd64.iso", 9<<20, 70*day)
	put("pve1/local/template/iso/virtio-win-0.1.271.iso", 3<<20, 120*day)
	put("pve1/local/template/cache/debian-13-standard_13.1-2_amd64.tar.zst", 2<<20, 15*day)
	put("pve1/local/template/cache/ubuntu-24.04-standard_24.04-2_amd64.tar.zst", 3<<20, 90*day)
	put("pve2/local/template/cache/alpine-3.22-default_20250617_amd64.tar.xz", 1<<20, 40*day)
	put("shared/nas-nfs/template/iso/Win11_24H2_English_x64.iso", 12<<20, 200*day)
	// The NAS also has copies of two of pve1's ISOs: local duplicates to
	// remove (virtio-win stays: VM 105 has it attached from local).
	put("shared/nas-nfs/template/iso/debian-13.2.0-amd64-netinst.iso", 6<<20, 20*day)
	put("shared/nas-nfs/template/iso/virtio-win-0.1.271.iso", 3<<20, 120*day)
}

// deleteFile removes an ISO image or template volume from disk.
func (p *PVE) deleteFile(node, storage, volid string) bool {
	dir := p.storageDir(node, storage)
	_, rest, ok := strings.Cut(volid, ":")
	if dir == "" || !ok {
		return false
	}
	sub, name, _ := strings.Cut(rest, "/")
	content := map[string]string{"iso": "iso", "vztmpl": "vztmpl"}[sub]
	if content == "" || strings.Contains(name, "/") {
		return false
	}
	return os.Remove(filepath.Join(dir, contentSub[content], name)) == nil
}
