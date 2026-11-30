package demo

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pylon-ve/pylon/internal/cleanup"
)

// SeedHost fills dir with a pretend node's /var/log (rotated logs, archived
// journal files, Proxmox task logs, some old and some new) so the demo's
// cleanup has something to find. Files already there are kept, so a
// cleanup's effect lasts until the demo's data dir is removed.
func SeedHost(dir, node string) cleanup.Paths {
	seedEtc(dir, node)
	p := cleanup.Paths{
		LogDir:     filepath.Join(dir, "var/log"),
		JournalDir: filepath.Join(dir, "var/log/journal"),
		TaskDir:    filepath.Join(dir, "var/log/pve/tasks"),
	}
	if _, err := os.Stat(p.LogDir); err == nil {
		return p
	}
	now := time.Now()
	file := func(rel string, size int, age time.Duration) {
		path := filepath.Join(p.LogDir, rel)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if os.WriteFile(path, make([]byte, size), 0o640) == nil {
			_ = os.Chtimes(path, now.Add(-age), now.Add(-age))
		}
	}
	day := 24 * time.Hour
	for _, n := range []string{"syslog", "daemon.log", "kern.log", "messages"} {
		file(n, 40<<10, 0)
		file(n+".1", 900<<10, day)
		for i := 2; i <= 8; i++ {
			file(fmt.Sprintf("%s.%d.gz", n, i), (i*130)<<10, time.Duration(i*7)*day)
		}
	}
	file("pveproxy/access.log", 80<<10, 0)
	for i := 1; i <= 12; i++ {
		file(fmt.Sprintf("pveproxy/access.log.%d.gz", i), 2<<20, time.Duration(i*5)*day)
	}
	file("apt/history.log", 4<<10, 0)
	file("apt/history.log.1.gz", 30<<10, 45*day)
	file("journal/4f2c9a/system.journal", 8<<20, 0)
	for i := 1; i <= 10; i++ {
		file(fmt.Sprintf("journal/4f2c9a/system@00062a%02x-%016x.journal", i, i), 16<<20, time.Duration(i*9)*day)
	}
	file("pve/tasks/index", 64<<10, 0)
	file("pve/tasks/active", 1<<10, 0)
	for i := 0; i < 60; i++ {
		age := time.Duration(i*6) * day
		start := now.Add(-age).Unix()
		file(fmt.Sprintf("pve/tasks/%X/UPID:pve1:%08X:%08X:%08X:vzdump:%d:root@pam:", i%16, 1000+i, 5000+i, start, 100+i%7), 6<<10, age)
	}
	return p
}

// seedEtc writes a pretend node's configuration under dir/etc (and root's
// SSH keys), for host config copies in the demo.
func seedEtc(dir, node string) {
	if _, err := os.Stat(filepath.Join(dir, "etc")); err == nil {
		return
	}
	put := func(rel, text string, mode os.FileMode) {
		path := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		_ = os.WriteFile(path, []byte(text), mode)
	}
	ip := map[string]string{"pve1": "10.0.0.11", "pve2": "10.0.0.12"}[node]
	put("etc/hostname", node+"\n", 0o644)
	put("etc/hosts", "127.0.0.1 localhost\n10.0.0.11 pve1.home.lan pve1\n10.0.0.12 pve2.home.lan pve2\n", 0o644)
	put("etc/resolv.conf", "search home.lan\nnameserver 10.0.0.53\n", 0o644)
	put("etc/network/interfaces", "auto lo\niface lo inet loopback\n\niface eno1 inet manual\n\nauto vmbr0\niface vmbr0 inet static\n\taddress "+ip+"/24\n\tgateway 10.0.0.1\n\tbridge-ports eno1\n\tbridge-stp off\n\tbridge-fd 0\n", 0o644)
	put("etc/apt/sources.list.d/pve.sources", "Types: deb\nURIs: http://download.proxmox.com/debian/pve\nSuites: trixie\nComponents: pve-no-subscription\n", 0o644)
	put("etc/ssh/ssh_host_ed25519_key", "-----BEGIN OPENSSH PRIVATE KEY-----\n(demo key)\n-----END OPENSSH PRIVATE KEY-----\n", 0o600)
	put("etc/ssh/ssh_host_ed25519_key.pub", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemo root@"+node+"\n", 0o644)
	put("etc/ssh/sshd_config", "PermitRootLogin prohibit-password\n", 0o644)
	put("root/.ssh/authorized_keys", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAdmin admin@laptop\n", 0o600)
	put("etc/fstab", "proc /proc proc defaults 0 0\n", 0o644)
	put("etc/pve/storage.cfg", "dir: local\n\tpath /var/lib/vz\n\tcontent iso,vztmpl,backup\n\nzfspool: local-zfs\n\tpool rpool/data\n\tcontent images,rootdir\n\nnfs: nas-nfs\n\tserver 10.0.0.5\n\texport /mnt/tank/pve\n\tpath /mnt/pve/nas-nfs\n\tcontent backup,iso\n", 0o640)
	put("etc/pve/datacenter.cfg", "keyboard: en-gb\n", 0o640)
	put("etc/pve/user.cfg", "user:root@pam:1:0::::::\n", 0o640)
	put("etc/pve/corosync.conf", "totem {\n  cluster_name: homelab\n}\n", 0o640)
	put("etc/pve/priv/authkey.key", "(demo secret)\n", 0o600)
	put("etc/pve/nodes/pve1/qemu-server/100.conf", "name: gateway\nmemory: 2048\nnet0: virtio=BC:24:11:00:64:00,bridge=vmbr0\n", 0o640)
	put("etc/pve/nodes/pve1/lxc/103.conf", "hostname: pihole\nmemory: 1024\n", 0o640)
	put("etc/pve/nodes/pve2/qemu-server/200.conf", "name: k3s-master\nmemory: 4096\n", 0o640)
	_ = os.Symlink("nodes/"+node+"/qemu-server", filepath.Join(dir, "etc/pve/qemu-server"))
	_ = os.Symlink("nodes/"+node+"/lxc", filepath.Join(dir, "etc/pve/lxc"))
	_ = os.Symlink("nodes/"+node, filepath.Join(dir, "etc/pve/local"))
}
