// Package demo provides a simulated Proxmox VE API and a fake vzdump so Pylon
// can be tried (and tested) without a real cluster. Login: root / demo.
package demo

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

type guest struct {
	VMID    int     `json:"vmid"`
	Type    string  `json:"type"`
	Node    string  `json:"node"`
	Name    string  `json:"name"`
	Status  string  `json:"status"`
	Tags    string  `json:"tags"`
	MaxCPU  float64 `json:"maxcpu"`
	MaxMem  int64   `json:"maxmem"`
	MaxDisk int64   `json:"maxdisk"`
	started time.Time
	load    float64
}

type task struct {
	UPID      string `json:"upid"`
	Node      string `json:"node"`
	Type      string `json:"type"`
	ID        string `json:"id"`
	User      string `json:"user"`
	StartTime int64  `json:"starttime"`
	EndTime   int64  `json:"endtime,omitempty"`
	Status    string `json:"status,omitempty"`
}

type PVE struct {
	mu     sync.Mutex
	guests []*guest
	tasks  []*task
	boot   time.Time
	acc    *access
	vols   []*localBackup
	net    map[string]*nodeNet

	// FilesDir, if set, holds the demo's ISO and template storages as real
	// folders: <FilesDir>/<node>/<storage>/template/{iso,cache} for local
	// storage and <FilesDir>/shared/<storage>/… for shared storage.
	FilesDir string
}

// localBackup is a vzdump archive on a node's backup storage (what Proxmox's
// own backup jobs write), for the cleanup page.
type localBackup struct {
	Node      string `json:"-"`
	Storage   string `json:"-"`
	Volid     string `json:"volid"`
	VMID      int    `json:"vmid"`
	Size      int64  `json:"size"`
	Ctime     int64  `json:"ctime"`
	Format    string `json:"format"`
	Protected int    `json:"protected,omitempty"`
	Content   string `json:"content"`
}

func seedLocalBackups(now time.Time) []*localBackup {
	var out []*localBackup
	add := func(node, storage, typ string, vmid int, age time.Duration, size int64, protected bool) {
		t := now.Add(-age)
		ext := "vma.zst"
		if typ == "lxc" {
			ext = "tar.zst"
		}
		name := fmt.Sprintf("vzdump-%s-%d-%s.%s", typ, vmid, t.UTC().Format("2006_01_02-15_04_05"), ext)
		out = append(out, &localBackup{Node: node, Storage: storage, Volid: storage + ":backup/" + name, VMID: vmid,
			Size: size, Ctime: t.Unix(), Format: ext, Protected: map[bool]int{true: 1}[protected], Content: "backup"})
	}
	day := 24 * time.Hour
	for i := 0; i < 8; i++ { // weekly Proxmox jobs, the oldest from two months ago
		add("pve1", "local", "qemu", 101, time.Duration(i*7)*day+3*time.Hour, 3*GiB+int64(i)*90<<20, false)
		add("pve1", "local", "lxc", 103, time.Duration(i*7)*day+3*time.Hour, 410<<20, false)
		add("pve1", "nas-nfs", "qemu", 102, time.Duration(i*9)*day+2*time.Hour, 21*GiB, i == 6)
		add("pve2", "local", "qemu", 200, time.Duration(i*7)*day+3*time.Hour, 5*GiB, false)
	}
	return out
}

const GiB = int64(1) << 30

func NewPVE() *PVE {
	now := time.Now()
	g := func(id int, typ, node, name, status, tags string, cpu float64, memG, diskG int64, load float64) *guest {
		return &guest{VMID: id, Type: typ, Node: node, Name: name, Status: status, Tags: tags, MaxCPU: cpu,
			MaxMem: memG * GiB, MaxDisk: diskG * GiB, started: now.Add(-time.Duration(mrand.IntN(400000)) * time.Second), load: load}
	}
	p := &PVE{acc: newAccess(), vols: seedLocalBackups(now), net: seedNetwork(), boot: now.Add(-23 * 24 * time.Hour), guests: []*guest{
		g(100, "qemu", "pve1", "gateway", "running", "network;prod", 2, 2, 16, 0.08),
		g(101, "qemu", "pve1", "home-assistant", "running", "iot;prod", 2, 4, 32, 0.12),
		g(102, "qemu", "pve1", "nextcloud", "running", "prod", 4, 8, 200, 0.22),
		g(103, "lxc", "pve1", "pihole", "running", "network", 1, 1, 8, 0.03),
		g(104, "lxc", "pve1", "jellyfin", "running", "media", 4, 6, 64, 0.35),
		g(105, "qemu", "pve1", "win11-lab", "stopped", "lab", 4, 8, 120, 0),
		g(106, "lxc", "pve1", "postgres", "running", "db;prod", 2, 4, 50, 0.15),
		g(200, "qemu", "pve2", "k3s-master", "running", "k8s", 2, 4, 40, 0.18),
		g(201, "qemu", "pve2", "k3s-worker-1", "running", "k8s", 4, 8, 80, 0.4),
		g(202, "qemu", "pve2", "k3s-worker-2", "running", "k8s", 4, 8, 80, 0.38),
		g(203, "lxc", "pve2", "gitea", "running", "dev", 2, 2, 30, 0.05),
		g(900, "qemu", "pve2", "debian-13-template", "stopped", "", 2, 2, 10, 0),
	}}
	for i := 0; i < 6; i++ {
		t := now.Add(-time.Duration(i*47+5) * time.Minute)
		p.addTask("pve1", []string{"vncproxy", "qmstart", "vzdump", "qmshutdown", "aptupdate", "vzstart"}[i],
			[]string{"101", "102", "", "105", "", "104"}[i], "root@pam", t, t.Add(time.Duration(5+i*3)*time.Second))
	}
	// Like a real node: a shell left open (still running) and failed backups
	// whose status is the full error message.
	p.addTask("pve1", "vncshell", "", "root@pam", now.Add(-time.Minute), time.Time{})
	for _, id := range []string{"210", "100"} {
		t := p.addTask("pve1", "vzdump", id, "root@pam", now.Add(-2*time.Minute), now.Add(-2*time.Minute+3*time.Second))
		t.Status = "could not get storage information for 'local': can't use storage 'local' for backups - wrong content type"
	}
	p.addTask("pve1", "vncshell", "", "root@pam", now.Add(-5*time.Hour), time.Time{})
	return p
}

func (p *PVE) addTask(node, typ, id, user string, start, end time.Time) *task {
	upid := fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%s:%s:", node, mrand.IntN(1<<24), mrand.IntN(1<<30), start.Unix(), typ, id, user)
	t := &task{UPID: upid, Node: node, Type: typ, ID: id, User: user, StartTime: start.Unix()}
	if !end.IsZero() {
		t.EndTime, t.Status = end.Unix(), "OK"
	}
	p.tasks = append([]*task{t}, p.tasks...)
	if len(p.tasks) > 60 {
		p.tasks = p.tasks[:60]
	}
	return t
}

func data(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
}

func wave(t time.Time, seed int, base float64) float64 {
	x := float64(t.Unix())/600 + float64(seed)
	v := base * (1 + 0.45*math.Sin(x) + 0.25*math.Sin(x*2.7+1.3) + 0.15*math.Sin(x*7.1))
	return math.Max(0, math.Min(1, v))
}

func (p *PVE) cpu(g *guest, t time.Time) float64 {
	if g.Status != "running" {
		return 0
	}
	return wave(t, g.VMID, g.load)
}

func (p *PVE) mem(g *guest, t time.Time) int64 {
	if g.Status != "running" {
		return 0
	}
	return int64(float64(g.MaxMem) * (0.35 + 0.4*wave(t, g.VMID+7, 0.6)))
}

type nodeInfo struct {
	name   string
	cpus   float64
	mem    int64
	disk   int64
	online bool
}

var nodes = []nodeInfo{{"pve1", 16, 64 * GiB, 1800 * GiB, true}, {"pve2", 12, 48 * GiB, 900 * GiB, true}}

func (p *PVE) nodeLoad(n nodeInfo, t time.Time) (cpu float64, mem int64) {
	for _, g := range p.guests {
		if g.Node == n.name {
			cpu += p.cpu(g, t) * g.MaxCPU / n.cpus
			mem += p.mem(g, t)
		}
	}
	return math.Min(cpu+0.02, 1), mem + 3*GiB
}

func (p *PVE) resources(typ string) []map[string]any {
	now := time.Now()
	var out []map[string]any
	if typ == "" || typ == "node" {
		for _, n := range nodes {
			cpu, mem := p.nodeLoad(n, now)
			out = append(out, map[string]any{"id": "node/" + n.name, "type": "node", "node": n.name, "status": "online",
				"cpu": cpu, "maxcpu": n.cpus, "mem": mem, "maxmem": n.mem, "disk": n.disk / 5, "maxdisk": n.disk,
				"uptime": int64(time.Since(p.boot).Seconds())})
		}
	}
	if typ == "" || typ == "vm" {
		for _, g := range p.guests {
			up := int64(0)
			if g.Status == "running" {
				up = int64(time.Since(g.started).Seconds())
			}
			tmpl := 0
			if strings.Contains(g.Name, "template") {
				tmpl = 1
			}
			out = append(out, map[string]any{"id": fmt.Sprintf("%s/%d", g.Type, g.VMID), "type": g.Type, "node": g.Node,
				"vmid": g.VMID, "name": g.Name, "status": g.Status, "tags": g.Tags, "cpu": p.cpu(g, now), "maxcpu": g.MaxCPU,
				"mem": p.mem(g, now), "maxmem": g.MaxMem, "disk": g.MaxDisk / 3, "maxdisk": g.MaxDisk, "uptime": up,
				"template": tmpl, "netin": up * 91234, "netout": up * 41234})
		}
	}
	if typ == "" || typ == "storage" {
		st := []struct {
			node, id, kind, content string
			used, total             int64
		}{
			{"pve1", "local", "dir", "iso,vztmpl,backup", 38 * GiB, 94 * GiB},
			{"pve1", "local-zfs", "zfspool", "images,rootdir", 612 * GiB, 1700 * GiB},
			{"pve2", "local", "dir", "iso,vztmpl,backup", 21 * GiB, 94 * GiB},
			{"pve2", "local-lvm", "lvmthin", "images,rootdir", 402 * GiB, 800 * GiB},
			{"pve1", "nas-nfs", "nfs", "backup,iso", 2400 * GiB, 7300 * GiB},
			{"pve2", "nas-nfs", "nfs", "backup,iso", 2400 * GiB, 7300 * GiB},
		}
		for _, s := range st {
			out = append(out, map[string]any{"id": "storage/" + s.node + "/" + s.id, "type": "storage", "node": s.node,
				"storage": s.id, "plugintype": s.kind, "content": s.content, "status": "available", "disk": s.used, "maxdisk": s.total,
				"shared": map[bool]int{true: 1, false: 0}[s.kind == "nfs"]})
		}
	}
	return out
}

func (p *PVE) find(node, typ string, vmid int) *guest {
	for _, g := range p.guests {
		if g.Node == node && g.Type == typ && g.VMID == vmid {
			return g
		}
	}
	return nil
}

// Handler serves /api2/json/... as seen from the first node.
func (p *PVE) Handler() http.Handler { return p.HandlerAs("pve1") }

// HandlerAs serves the API as seen from node: in a real cluster each node's
// API is local, which matters for storage paths (/storage/<id>).
func (p *PVE) HandlerAs(self string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		parts := strings.Split(strings.Trim(path, "/"), "/")
		_ = r.ParseForm()

		if path == "/access/ticket" && r.Method == http.MethodPost {
			u, pw := r.PostForm.Get("username"), r.PostForm.Get("password")
			if p.acc.login(u, pw) {
				data(w, map[string]any{"ticket": "PVE:" + u + ":DEMO", "CSRFPreventionToken": "demo", "username": u})
				return
			}
			w.WriteHeader(401)
			data(w, nil)
			return
		}
		authz := r.Header.Get("Authorization")
		if c, err := r.Cookie("PVEAuthCookie"); (err != nil || !strings.HasPrefix(c.Value, "PVE:")) && !strings.HasPrefix(authz, "PVEAPIToken=") {
			w.WriteHeader(401)
			data(w, nil)
			return
		}
		// Tokens: a secret of "wrong" is rejected like a bad secret; a token
		// named "privsep" has Privilege Separation on and no permissions.
		if strings.HasSuffix(authz, "=wrong") {
			w.WriteHeader(401)
			data(w, nil)
			return
		}
		if strings.Contains(authz, "!privsep=") && (path == "/access/permissions" || path == "/cluster/resources") {
			if path == "/access/permissions" {
				data(w, map[string]any{})
			} else {
				data(w, []any{}) // a token without VM.Audit sees no guests
			}
			return
		}

		caller := ""
		if c, err := r.Cookie("PVEAuthCookie"); err == nil && !strings.HasPrefix(authz, "PVEAPIToken=") {
			if f := strings.Split(c.Value, ":"); len(f) == 3 {
				caller = f[1]
			}
		}
		if strings.HasPrefix(path, "/access/") && p.acc.route(w, r, path, caller) {
			return
		}

		if len(parts) == 2 && parts[0] == "storage" && r.Method == http.MethodGet {
			p.storageConfig(w, self, parts[1])
			return
		}
		if p.storageContent(w, r, path, parts) {
			return
		}
		if len(parts) >= 3 && parts[0] == "nodes" && parts[2] == "network" {
			p.network(w, r, parts[1], parts[3:])
			return
		}

		switch {
		case path == "/version":
			data(w, map[string]any{"version": "9.1.1", "release": "9.1", "repoid": "demo"})
		case path == "/cluster/status":
			out := []map[string]any{{"type": "cluster", "name": "homelab", "quorate": 1, "nodes": len(nodes)}}
			for i, n := range nodes {
				out = append(out, map[string]any{"type": "node", "name": n.name, "online": 1, "local": map[bool]int{true: 1}[i == 0], "ip": fmt.Sprintf("10.0.0.%d", 11+i)})
			}
			data(w, out)
		case path == "/cluster/resources":
			data(w, p.resources(r.URL.Query().Get("type")))
		case path == "/cluster/tasks":
			data(w, p.tasks)
		case path == "/nodes":
			var out []map[string]any
			for _, r := range p.resources("node") {
				r["level"] = ""
				out = append(out, r)
			}
			data(w, out)
		case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "status":
			for _, n := range nodes {
				if n.name == parts[1] {
					cpu, mem := p.nodeLoad(n, time.Now())
					data(w, map[string]any{"cpu": cpu, "uptime": int64(time.Since(p.boot).Seconds()),
						"loadavg":  []string{fmt.Sprintf("%.2f", cpu*n.cpus), "1.20", "1.05"},
						"memory":   map[string]int64{"used": mem, "total": n.mem, "free": n.mem - mem},
						"rootfs":   map[string]int64{"used": 12 * GiB, "total": 94 * GiB},
						"swap":     map[string]int64{"used": 0, "total": 8 * GiB},
						"cpuinfo":  map[string]any{"model": "AMD Ryzen 9 7950X 16-Core Processor", "cpus": n.cpus, "sockets": 1},
						"kversion": "Linux 6.14.11-4-pve", "pveversion": "pve-manager/9.1.1/demo"})
					return
				}
			}
			w.WriteHeader(404)
			data(w, nil)
		case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "rrddata":
			p.rrd(w, r, func(t time.Time) map[string]any {
				for _, n := range nodes {
					if n.name == parts[1] {
						cpu, mem := p.nodeLoad(n, t)
						return map[string]any{"cpu": cpu, "memused": mem, "memtotal": n.mem, "netin": 2e6 * wave(t, 3, 0.5), "netout": 9e5 * wave(t, 9, 0.5), "iowait": 0.01 * wave(t, 5, 0.5)}
					}
				}
				return nil
			})
		case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "storage":
			var out []map[string]any
			want := r.URL.Query().Get("content")
			for _, s := range p.resources("storage") {
				if s["node"] == parts[1] && (want == "" || strings.Contains(s["content"].(string), want)) {
					out = append(out, map[string]any{"storage": s["storage"], "type": s["plugintype"], "content": s["content"],
						"used": s["disk"], "total": s["maxdisk"], "avail": s["maxdisk"].(int64) - s["disk"].(int64), "active": 1, "enabled": 1, "shared": s["shared"]})
				}
			}
			data(w, out)
		case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "tasks":
			var out []*task
			for _, t := range p.tasks {
				if t.Node == parts[1] {
					out = append(out, t)
				}
			}
			data(w, out)
		case len(parts) == 5 && parts[0] == "nodes" && parts[2] == "tasks" && parts[4] == "status":
			for _, t := range p.tasks {
				if t.UPID == parts[3] {
					st := "running"
					if t.EndTime != 0 {
						st = "stopped"
					}
					data(w, map[string]any{"status": st, "exitstatus": t.Status, "upid": t.UPID})
					return
				}
			}
			data(w, map[string]any{"status": "stopped", "exitstatus": "OK"})
		case len(parts) == 5 && parts[0] == "nodes" && parts[2] == "tasks" && parts[4] == "log":
			data(w, []map[string]any{{"n": 1, "t": "starting task (demo)"}, {"n": 2, "t": "TASK OK"}})
		case len(parts) == 3 && parts[0] == "nodes" && (parts[2] == "qemu" || parts[2] == "lxc") && r.Method == http.MethodPost:
			// restore
			vmid, _ := strconv.Atoi(r.PostForm.Get("vmid"))
			if g := p.find(parts[1], parts[2], vmid); g != nil && r.PostForm.Get("force") != "1" {
				w.WriteHeader(500)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": fmt.Sprintf("unable to restore VM %d - VM %d already exists on node '%s'\n", vmid, vmid, parts[1])})
				return
			}
			if p.find(parts[1], parts[2], vmid) == nil {
				p.guests = append(p.guests, &guest{VMID: vmid, Type: parts[2], Node: parts[1], Name: fmt.Sprintf("restored-%d", vmid),
					Status: "stopped", MaxCPU: 2, MaxMem: 2 * GiB, MaxDisk: 32 * GiB, load: 0.1})
			}
			t := p.addTask(parts[1], map[string]string{"qemu": "qmrestore", "lxc": "vzrestore"}[parts[2]], strconv.Itoa(vmid), "root@pam", time.Now(), time.Now().Add(time.Second))
			data(w, t.UPID)
		case len(parts) >= 4 && parts[0] == "nodes" && (parts[2] == "qemu" || parts[2] == "lxc"):
			vmid, _ := strconv.Atoi(parts[3])
			g := p.find(parts[1], parts[2], vmid)
			if g == nil {
				w.WriteHeader(404)
				data(w, nil)
				return
			}
			p.guestRoute(w, r, g, parts[4:])
		default:
			w.WriteHeader(501)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "not simulated in demo mode: " + path})
		}
	})
}

func (p *PVE) guestRoute(w http.ResponseWriter, r *http.Request, g *guest, rest []string) {
	switch {
	case len(rest) == 2 && rest[0] == "status" && rest[1] == "current":
		data(w, map[string]any{"status": g.Status, "cpu": p.cpu(g, time.Now()), "mem": p.mem(g, time.Now()), "maxmem": g.MaxMem,
			"cpus": g.MaxCPU, "uptime": int64(time.Since(g.started).Seconds()), "name": g.Name, "qmpstatus": g.Status, "ha": map[string]any{"managed": 0}})
	case len(rest) == 2 && rest[0] == "status" && r.Method == http.MethodPost:
		action := rest[1]
		typ := map[string]string{"qemu": "qm", "lxc": "vz"}[g.Type] + action
		switch action {
		case "start", "resume":
			g.Status, g.started = "running", time.Now()
		case "stop", "shutdown":
			g.Status = "stopped"
		case "reboot", "reset":
			g.started = time.Now()
		case "suspend":
			g.Status = "paused"
		default:
			w.WriteHeader(400)
			data(w, nil)
			return
		}
		t := p.addTask(g.Node, typ, strconv.Itoa(g.VMID), "root@pam", time.Now(), time.Now().Add(2*time.Second))
		data(w, t.UPID)
	case len(rest) == 1 && rest[0] == "config":
		if g.Type == "qemu" {
			cfg := map[string]any{"name": g.Name, "cores": g.MaxCPU, "sockets": 1, "memory": g.MaxMem >> 20, "ostype": "l26",
				"scsi0": fmt.Sprintf("local-zfs:vm-%d-disk-0,discard=on,size=%dG", g.VMID, g.MaxDisk/GiB),
				"bios":  "ovmf", "machine": "q35", "agent": "1", "boot": "order=scsi0", "tags": g.Tags, "onboot": 1}
			if g.VMID == 105 { // the lab VM still has its driver ISO attached
				cfg["ide2"] = "local:iso/virtio-win-0.1.271.iso,media=cdrom,size=3M"
			}
			for k, v := range guestNets(g) {
				cfg[k] = v
			}
			data(w, cfg)
		} else {
			cfg := map[string]any{"hostname": g.Name, "cores": g.MaxCPU, "memory": g.MaxMem >> 20, "swap": 512, "ostype": "debian",
				"rootfs": fmt.Sprintf("local-zfs:subvol-%d-disk-0,size=%dG", g.VMID, g.MaxDisk/GiB), "unprivileged": 1, "tags": g.Tags, "onboot": 1}
			for k, v := range guestNets(g) {
				cfg[k] = v
			}
			data(w, cfg)
		}
	case g.Type == "lxc" && len(rest) == 1 && rest[0] == "interfaces",
		g.Type == "qemu" && len(rest) == 2 && rest[0] == "agent" && rest[1] == "network-get-interfaces":
		p.guestIPs(w, g)
	case len(rest) == 1 && rest[0] == "rrddata":
		p.rrd(w, r, func(t time.Time) map[string]any {
			return map[string]any{"cpu": p.cpu(g, t), "mem": p.mem(g, t), "maxmem": g.MaxMem, "netin": 4e5 * wave(t, g.VMID+1, g.load+0.1), "netout": 2e5 * wave(t, g.VMID+2, g.load+0.1), "diskread": 1e6 * wave(t, g.VMID+3, g.load), "diskwrite": 6e5 * wave(t, g.VMID+4, g.load)}
		})
	case len(rest) == 1 && rest[0] == "snapshot":
		data(w, []map[string]any{{"name": "current", "description": "You are here!"}})
	default:
		w.WriteHeader(501)
		data(w, nil)
	}
}

func (p *PVE) rrd(w http.ResponseWriter, r *http.Request, f func(time.Time) map[string]any) {
	step := map[string]time.Duration{"hour": time.Minute, "day": 30 * time.Minute, "week": 3 * time.Hour}[r.URL.Query().Get("timeframe")]
	if step == 0 {
		step = time.Minute
	}
	now := time.Now().Truncate(step)
	var out []map[string]any
	for i := 69; i >= 0; i-- {
		t := now.Add(-time.Duration(i) * step)
		m := f(t)
		if m == nil {
			continue
		}
		m["time"] = t.Unix()
		out = append(out, m)
	}
	data(w, out)
}

// Start runs the fake API on a loopback port and returns its base URL.
func (p *PVE) Start() string {
	srv := httptest.NewServer(p.Handler())
	return srv.URL
}

// StartAs serves the API as seen from node (for a demo agent on that node).
func (p *PVE) StartAs(node string) string {
	srv := httptest.NewServer(p.HandlerAs(node))
	return srv.URL
}

// FakeVzdump imitates `vzdump <vmid> --stdout ...`: progress on stderr,
// a few MiB of compressible data on stdout.
// fakeLXC are the demo's containers; fake vzdump writes a tar for them.
var fakeLXC = map[int]bool{103: true, 104: true, 106: true, 203: true}

func FakeVzdump(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: vzdump <vmid> --stdout")
		return 2
	}
	vmid, _ := strconv.Atoi(args[0])
	log := func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, "INFO: "+f+"\n", a...)
	}
	log("starting new backup job: vzdump %s", strings.Join(args, " "))
	log("Starting Backup of VM %d (demo)", vmid)
	log("Backup started at %s", time.Now().Format("2006-01-02 15:04:05"))
	log("status = running")
	log("creating vzdump archive on stdout")
	size := (8 + vmid%7*3) << 20
	compress := ""
	for i, a := range args {
		if a == "--compress" && i+1 < len(args) {
			compress = args[i+1]
		}
	}
	var out io.Writer = os.Stdout
	var closer io.Closer
	switch compress {
	case "zstd":
		zw, _ := zstd.NewWriter(os.Stdout, zstd.WithEncoderLevel(zstd.SpeedFastest))
		out, closer = zw, zw
	case "gzip":
		gw := gzip.NewWriter(os.Stdout)
		out, closer = gw, gw
	}
	next := 4 << 20
	progress := func(n int) {
		for n >= next {
			log("%3d%% (%d MiB of %d MiB) in %ds", min(next*100/size, 100), next>>20, size>>20, next>>22)
			next += 4 << 20
		}
		time.Sleep(60 * time.Millisecond)
	}
	write := WriteVMA
	if fakeLXC[vmid] {
		write = WriteTar
	}
	if err := write(out, size, progress); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		return 1
	}
	if closer != nil {
		if err := closer.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			return 1
		}
	}
	log("backup is sparse: 0 B (0%%) total zero data")
	log("transferred %d MiB", size>>20)
	log("Finished Backup of VM %d", vmid)
	return 0
}

// storageContent serves GET and DELETE /nodes/<node>/storage/<storage>/content[/<volid>].
// The volume id has a "/" in it, so it's taken from the rest of the path.
func (p *PVE) storageContent(w http.ResponseWriter, r *http.Request, path string, parts []string) bool {
	if len(parts) < 5 || parts[0] != "nodes" || parts[2] != "storage" || parts[4] != "content" {
		return false
	}
	node, storage := parts[1], parts[3]
	shared := storage == "nas-nfs" // shared storage: the same files on every node
	on := func(v *localBackup) bool { return v.Storage == storage && (shared || v.Node == node) }
	volid := strings.Join(parts[5:], "/")
	switch {
	case r.Method == http.MethodGet && volid == "" && (r.URL.Query().Get("content") == "iso" || r.URL.Query().Get("content") == "vztmpl"):
		data(w, p.files(node, storage, r.URL.Query().Get("content")))
	case r.Method == http.MethodGet && volid == "":
		out := []*localBackup{}
		for _, v := range p.vols {
			if on(v) {
				out = append(out, v)
			}
		}
		data(w, out)
	case r.Method == http.MethodDelete && (strings.Contains(volid, ":iso/") || strings.Contains(volid, ":vztmpl/")):
		if p.deleteFile(node, storage, volid) {
			t := p.addTask(node, "imgdel", "", "root@pam", time.Now(), time.Now())
			data(w, t.UPID)
			return true
		}
		w.WriteHeader(500)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "volume does not exist\n"})
	case r.Method == http.MethodDelete && volid != "":
		for i, v := range p.vols {
			if on(v) && v.Volid == volid {
				if v.Protected == 1 {
					w.WriteHeader(500)
					_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "backup is protected\n"})
					return true
				}
				p.vols = append(p.vols[:i], p.vols[i+1:]...)
				t := p.addTask(node, "imgdel", "", "root@pam", time.Now(), time.Now())
				data(w, t.UPID)
				return true
			}
		}
		w.WriteHeader(500)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "volume does not exist\n"})
	default:
		w.WriteHeader(501)
		data(w, nil)
	}
	return true
}
