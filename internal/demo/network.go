package demo

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// netIface is one entry of a node's /etc/network/interfaces, as Proxmox's
// /nodes/<node>/network returns it.
type netIface struct {
	Iface           string `json:"iface"`
	Type            string `json:"type"` // eth | bridge | bond | vlan
	Active          int    `json:"active,omitempty"`
	Autostart       int    `json:"autostart,omitempty"`
	Method          string `json:"method"`
	CIDR            string `json:"cidr,omitempty"`
	Gateway         string `json:"gateway,omitempty"`
	BridgePorts     string `json:"bridge_ports,omitempty"`
	BridgeVlanAware int    `json:"bridge_vlan_aware,omitempty"`
	VlanRawDevice   string `json:"vlan-raw-device,omitempty"`
	VlanID          string `json:"vlan-id,omitempty"`
	Comments        string `json:"comments,omitempty"`
	Exists          int    `json:"exists,omitempty"`
}

// nodeNet is a node's network config: what's running, and the edited copy
// waiting to be applied (nil when there are no changes), like Proxmox's
// interfaces.new.
type nodeNet struct {
	live, pending []netIface
}

func seedNetwork() map[string]*nodeNet {
	eth := func(name, comment string, active bool) netIface {
		return netIface{Iface: name, Type: "eth", Active: map[bool]int{true: 1}[active], Autostart: 0, Method: "manual", Exists: 1, Comments: comment}
	}
	return map[string]*nodeNet{
		"pve1": {live: []netIface{
			eth("eno1", "", true), eth("eno2", "", true), eth("enp5s0", "10 GbE, not cabled", false),
			{Iface: "vmbr0", Type: "bridge", Active: 1, Autostart: 1, Method: "static", CIDR: "10.0.0.11/24", Gateway: "10.0.0.1", BridgePorts: "eno1", Comments: "LAN"},
			{Iface: "vmbr1", Type: "bridge", Active: 1, Autostart: 1, Method: "manual", BridgePorts: "eno2", BridgeVlanAware: 1, Comments: "IoT and lab VLANs"},
			{Iface: "vmbr1.30", Type: "vlan", Active: 1, Autostart: 1, Method: "static", CIDR: "10.30.0.11/24", VlanRawDevice: "vmbr1", VlanID: "30", Comments: "Management"},
		}},
		"pve2": {live: []netIface{
			eth("eno1", "", true),
			{Iface: "vmbr0", Type: "bridge", Active: 1, Autostart: 1, Method: "static", CIDR: "10.0.0.12/24", Gateway: "10.0.0.1", BridgePorts: "eno1", Comments: "LAN"},
		}},
	}
}

// guestNets are the demo guests' network devices (netN in their config).
func guestNets(g *guest) map[string]string {
	mac := func(n int) string { return fmt.Sprintf("BC:24:11:%02X:%02X:%02X", g.VMID/256, g.VMID%256, n) }
	if g.Type == "lxc" {
		nets := map[string]string{"net0": "name=eth0,bridge=vmbr0,firewall=1,hwaddr=" + mac(0) + ",ip=dhcp,type=veth"}
		switch g.VMID {
		case 103: // pihole has a fixed address
			nets["net0"] = "name=eth0,bridge=vmbr0,firewall=1,gw=10.0.0.1,hwaddr=" + mac(0) + ",ip=10.0.0.53/24,type=veth"
		case 104: // jellyfin also sits on the IoT VLAN
			nets["net1"] = "name=eth1,bridge=vmbr1,hwaddr=" + mac(1) + ",ip=dhcp,tag=20,type=veth"
		}
		return nets
	}
	nets := map[string]string{"net0": "virtio=" + mac(0) + ",bridge=vmbr0,firewall=1"}
	switch g.VMID {
	case 101: // home-assistant: LAN plus the IoT VLAN
		nets["net1"] = "virtio=" + mac(1) + ",bridge=vmbr1,tag=20"
	case 105: // the lab VM lives only on the lab VLAN
		nets["net0"] = "e1000=" + mac(0) + ",bridge=vmbr1,tag=40"
	}
	return nets
}

// guestIP is the demo address of a guest's NIC: LAN 10.0.0.x, VLAN n 10.n.0.x.
func guestIP(g *guest, conf string) string {
	vlan := 0
	for _, kv := range strings.Split(conf, ",") {
		if v, ok := strings.CutPrefix(kv, "tag="); ok {
			vlan, _ = strconv.Atoi(v)
		}
		if v, ok := strings.CutPrefix(kv, "ip="); ok && v != "dhcp" {
			return v
		}
	}
	host := 100 + g.VMID%100
	if g.Node == "pve2" {
		host += 50
	}
	if vlan > 0 {
		return fmt.Sprintf("10.%d.0.%d/24", vlan, host)
	}
	return fmt.Sprintf("10.0.0.%d/24", host)
}

func confValue(conf, key string) string {
	for _, kv := range strings.Split(conf, ",") {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

func nicMAC(conf string) string {
	if v := confValue(conf, "hwaddr"); v != "" {
		return v
	}
	first, _, _ := strings.Cut(conf, ",")
	_, mac, _ := strings.Cut(first, "=")
	return mac
}

func sortedNets(nets map[string]string) []string {
	keys := make([]string, 0, len(nets))
	for k := range nets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// guestIPs serves the running guest's addresses: the LXC interfaces call, or
// the QEMU guest agent's network-get-interfaces.
func (p *PVE) guestIPs(w http.ResponseWriter, g *guest) {
	if g.Status != "running" {
		w.WriteHeader(500)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": fmt.Sprintf("VM %d is not running\n", g.VMID)})
		return
	}
	nets := guestNets(g)
	if g.Type == "lxc" {
		out := []map[string]any{{"name": "lo", "hwaddr": "00:00:00:00:00:00", "inet": "127.0.0.1/8", "inet6": "::1/128"}}
		for _, k := range sortedNets(nets) {
			c := nets[k]
			out = append(out, map[string]any{"name": confValue(c, "name"), "hwaddr": strings.ToLower(nicMAC(c)), "inet": guestIP(g, c),
				"inet6": fmt.Sprintf("fd00::%x/64", g.VMID)})
		}
		data(w, out)
		return
	}
	if g.VMID == 102 { // nextcloud: no guest agent inside
		w.WriteHeader(500)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "QEMU guest agent is not running\n"})
		return
	}
	res := []map[string]any{{"name": "lo", "hardware-address": "00:00:00:00:00:00",
		"ip-addresses": []map[string]any{{"ip-address-type": "ipv4", "ip-address": "127.0.0.1", "prefix": 8}}}}
	for i, k := range sortedNets(nets) {
		ip, prefix, _ := strings.Cut(guestIP(g, nets[k]), "/")
		pl, _ := strconv.Atoi(prefix)
		res = append(res, map[string]any{"name": fmt.Sprintf("ens%d", 18+i), "hardware-address": strings.ToLower(nicMAC(nets[k])),
			"ip-addresses": []map[string]any{{"ip-address-type": "ipv4", "ip-address": ip, "prefix": pl},
				{"ip-address-type": "ipv6", "ip-address": fmt.Sprintf("fe80::be24:11ff:fe%02x:%x", i, g.VMID), "prefix": 64}}})
	}
	data(w, map[string]any{"result": res})
}

// network serves /nodes/<node>/network[/<iface>]: list, create, edit, delete,
// apply (PUT on the list) and revert (DELETE on the list).
func (p *PVE) network(w http.ResponseWriter, r *http.Request, node string, rest []string) {
	nn := p.net[node]
	if nn == nil {
		w.WriteHeader(404)
		data(w, nil)
		return
	}
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": msg + "\n"})
	}
	current := func() []netIface {
		if nn.pending != nil {
			return nn.pending
		}
		return nn.live
	}
	edit := func() []netIface {
		if nn.pending == nil {
			nn.pending = append([]netIface(nil), nn.live...)
		}
		return nn.pending
	}
	find := func(list []netIface, name string) int {
		for i, x := range list {
			if x.Iface == name {
				return i
			}
		}
		return -1
	}
	apply := func(x *netIface) string {
		f := r.PostForm
		for _, d := range strings.Split(f.Get("delete"), ",") {
			switch strings.TrimSpace(d) {
			case "cidr":
				x.CIDR = ""
			case "gateway":
				x.Gateway = ""
			case "bridge_ports":
				x.BridgePorts = ""
			case "bridge_vlan_aware":
				x.BridgeVlanAware = 0
			case "comments":
				x.Comments = ""
			}
		}
		if f.Has("cidr") {
			x.CIDR = f.Get("cidr")
		}
		if f.Has("gateway") {
			x.Gateway = f.Get("gateway")
		}
		if f.Has("bridge_ports") {
			x.BridgePorts = f.Get("bridge_ports")
		}
		if f.Has("bridge_vlan_aware") {
			x.BridgeVlanAware, _ = strconv.Atoi(f.Get("bridge_vlan_aware"))
		}
		if f.Has("autostart") {
			x.Autostart, _ = strconv.Atoi(f.Get("autostart"))
		}
		if f.Has("comments") {
			x.Comments = f.Get("comments")
		}
		if f.Has("vlan-raw-device") {
			x.VlanRawDevice = f.Get("vlan-raw-device")
		}
		if f.Has("vlan-id") {
			x.VlanID = f.Get("vlan-id")
		}
		x.Method = "manual"
		if x.CIDR != "" {
			x.Method = "static"
		}
		if x.CIDR != "" && !strings.Contains(x.CIDR, "/") {
			return "cidr: invalid format - value does not look like a valid CIDR network"
		}
		return ""
	}
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		list := append([]netIface(nil), current()...)
		if t := r.URL.Query().Get("type"); t != "" {
			list = list[:0]
			for _, x := range current() {
				if x.Type == t || (t == "any_bridge" && x.Type == "bridge") {
					list = append(list, x)
				}
			}
		}
		out := map[string]any{"data": list}
		if nn.pending != nil {
			out["changes"] = "--- /etc/network/interfaces\n+++ /etc/network/interfaces.new\n(demo: pending changes)\n"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	case len(rest) == 0 && r.Method == http.MethodPost:
		name, typ := r.PostForm.Get("iface"), r.PostForm.Get("type")
		if name == "" || (typ != "bridge" && typ != "vlan") {
			fail(400, "parameter verification failed: iface and type (bridge or vlan) are required in the demo")
			return
		}
		if find(current(), name) >= 0 {
			fail(500, "interface '"+name+"' already exists")
			return
		}
		x := netIface{Iface: name, Type: typ, Active: 0}
		if msg := apply(&x); msg != "" {
			fail(400, "parameter verification failed: "+msg)
			return
		}
		nn.pending = append(edit(), x)
		data(w, nil)
	case len(rest) == 0 && r.Method == http.MethodPut: // apply
		if nn.pending != nil {
			nn.live = nn.pending
			for i := range nn.live {
				if nn.live[i].Type != "eth" {
					nn.live[i].Active = 1
				}
			}
			nn.pending = nil
		}
		t := p.addTask(node, "srvreload", "networking", "root@pam", time.Now(), time.Now().Add(time.Second))
		data(w, t.UPID)
	case len(rest) == 0 && r.Method == http.MethodDelete: // revert
		nn.pending = nil
		data(w, nil)
	case len(rest) == 1 && r.Method == http.MethodGet:
		if i := find(current(), rest[0]); i >= 0 {
			data(w, current()[i])
			return
		}
		fail(500, "interface does not exist")
	case len(rest) == 1 && r.Method == http.MethodPut:
		list := edit()
		i := find(list, rest[0])
		if i < 0 {
			fail(500, "interface does not exist")
			return
		}
		x := list[i]
		if msg := apply(&x); msg != "" {
			fail(400, "parameter verification failed: "+msg)
			return
		}
		list[i] = x
		data(w, nil)
	case len(rest) == 1 && r.Method == http.MethodDelete:
		list := edit()
		i := find(list, rest[0])
		if i < 0 {
			fail(500, "interface does not exist")
			return
		}
		nn.pending = append(list[:i:i], list[i+1:]...)
		data(w, nil)
	default:
		fail(501, "not simulated in demo mode")
	}
}
