package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// HostPaths are what a host config copy holds, besides HostSpec.ExtraPaths:
// what it takes to rebuild a node as it was. Missing ones are skipped.
var HostPaths = []string{
	"/etc/pve", // cluster and guest config, storage.cfg, users, firewall, certificates
	"/etc/network/interfaces", "/etc/network/interfaces.d",
	"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/timezone",
	"/etc/fstab", "/etc/vzdump.conf",
	"/etc/ssh", "/root/.ssh",
	"/etc/apt/sources.list", "/etc/apt/sources.list.d",
	"/etc/modules", "/etc/modprobe.d", "/etc/kernel/cmdline", "/etc/default/grub",
	"/etc/sysctl.conf", "/etc/sysctl.d",
	"/etc/crontab", "/etc/cron.d", "/var/spool/cron/crontabs",
	"/etc/frr", "/etc/multipath.conf", "/etc/iscsi/iscsid.conf",
	"/etc/default/pylon",
}

// Limits keep a mistaken extra path (e.g. /var) from uploading gigabytes.
const (
	hostMaxFile  = 64 << 20
	hostMaxTotal = 1 << 30
)

// HostSpec asks a node for a copy of its own configuration.
type HostSpec struct {
	Node              string        `json:"node"`
	Target            config.Target `json:"target"`
	EncryptRecipient  string        `json:"encryptRecipient,omitempty"`
	EncryptPassphrase string        `json:"encryptPassphrase,omitempty"`
	ExtraPaths        []string      `json:"extraPaths,omitempty"`
}

type HostResult struct {
	Key      string   `json:"key"`
	Bytes    int64    `json:"bytes"`
	SHA256   string   `json:"sha256"`
	Duration float64  `json:"durationSeconds"`
	Files    int      `json:"files"`
	Skipped  []string `json:"skipped,omitempty"`
}

// HostConfig streams tar → gzip → age → S3: the node's config files, plus the
// installed package list, versions and a restore guide under pylon/.
func (x *LocalExecutor) HostConfig(ctx context.Context, spec HostSpec, ev Events) (HostResult, error) {
	pc := x.Conf()
	rc, encName, err := recipient(config.Job{EncryptRecipient: spec.EncryptRecipient, EncryptPassphrase: spec.EncryptPassphrase})
	if err != nil {
		return HostResult{}, fmt.Errorf("encryption key: %w", err)
	}
	if rc == nil {
		return HostResult{}, errors.New("host config copies hold secrets (/etc/pve/priv, SSH host keys), so set an encryption key first")
	}
	store, err := s3store.New(spec.Target)
	if err != nil {
		return HostResult{}, err
	}
	start := time.Now()
	key := s3store.HostKey(pc.Node, start, true)
	ev.Logf("▶ host config of %s → %s", pc.Node, key)

	root := x.HostRoot
	if root == "" {
		root = "/"
	}
	paths := append(append([]string(nil), HostPaths...), spec.ExtraPaths...)

	var files int
	var skipped []string
	pr, pw := io.Pipe()
	go func() {
		enc, err := age.Encrypt(pw, rc)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		gz := gzip.NewWriter(enc)
		tw := tar.NewWriter(gz)
		w := &hostTar{tw: tw, ctx: ctx}
		for _, p := range paths {
			if err := w.add(root, p); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		// Pylon's own settings (S3 targets, jobs) from its real data dir, and
		// the key their secrets are encrypted with (safe here: the whole
		// copy is age-encrypted, and the settings are useless without it).
		if x.DataDir != "" {
			for _, f := range []string{"config.json", config.KeyFile} {
				b, err := os.ReadFile(filepath.Join(x.DataDir, f))
				if err != nil {
					continue
				}
				name := strings.TrimPrefix(filepath.ToSlash(filepath.Join(x.DataDir, f)), "/")
				if root != "/" {
					name = "var/lib/pylon/" + f
				}
				if err := w.file(name, b, 0o600, start); err != nil {
					pw.CloseWithError(err)
					return
				}
			}
		}
		for _, g := range x.hostReports(ctx, pc.Node, start, paths) {
			if err := w.file(g.name, g.data, 0o644, start); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		files, skipped = w.files, w.skipped
		for _, c := range []io.Closer{tw, gz, enc} {
			if err := c.Close(); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		pw.Close()
	}()

	h := sha256.New()
	size, err := store.Upload(ctx, key, &countingReader{r: io.TeeReader(pr, h), add: ev.AddBytes})
	if err != nil {
		_ = pr.CloseWithError(err)
		return HostResult{}, err
	}
	res := HostResult{Key: key, Bytes: size, SHA256: hex.EncodeToString(h.Sum(nil)), Duration: time.Since(start).Seconds(), Files: files, Skipped: skipped}
	m := s3store.FileManifest{Key: key, Kind: "host", Name: filepath.Base(key), SHA256: res.SHA256, Size: size, Node: pc.Node,
		Encryption: encName, Created: start.UTC(), Duration: res.Duration, Pylon: Version, Files: files}
	if err := store.PutFileManifest(ctx, m); err != nil {
		ev.Logf("   warning: manifest not written: %v", err)
	}
	for _, s := range skipped {
		ev.Logf("   skipped %s", s)
	}
	ev.Logf("✓ %s: %d files, %s encrypted", pc.Node, files, HumanBytes(size))
	return res, nil
}

type hostTar struct {
	tw      *tar.Writer
	ctx     context.Context
	files   int
	total   int64
	skipped []string
	seen    map[string]bool
}

// add writes path (a file or a whole folder, symlinks kept as links) from
// under root. Missing paths are left out quietly: not every node has them.
func (w *hostTar) add(root, path string) error {
	if w.seen == nil {
		w.seen = map[string]bool{}
	}
	full := filepath.Join(root, path)
	if _, err := os.Lstat(full); err != nil {
		return nil
	}
	return filepath.WalkDir(full, func(p string, d fs.DirEntry, err error) error {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		name := filepath.ToSlash(rel)
		if err != nil {
			w.skipped = append(w.skipped, "/"+name+": "+err.Error())
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if w.seen[name] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		w.seen[name] = true
		info, err := d.Info()
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir():
			return w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()})
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return nil
			}
			return w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777, ModTime: info.ModTime()})
		case !info.Mode().IsRegular():
			return nil // sockets, devices, pipes
		case info.Size() > hostMaxFile:
			w.skipped = append(w.skipped, fmt.Sprintf("/%s: %s is over the %s limit for one file", name, HumanBytes(info.Size()), HumanBytes(hostMaxFile)))
			return nil
		case w.total+info.Size() > hostMaxTotal:
			w.skipped = append(w.skipped, "/"+name+": the copy reached its 1 GiB limit")
			return nil
		}
		// Read whole files first: /etc/pve is a live cluster filesystem and a
		// file can change size between stat and read.
		b, err := os.ReadFile(p)
		if err != nil {
			w.skipped = append(w.skipped, "/"+name+": "+err.Error())
			return nil
		}
		w.total += int64(len(b))
		return w.file(name, b, info.Mode().Perm(), info.ModTime())
	})
}

func (w *hostTar) file(name string, b []byte, mode fs.FileMode, t time.Time) error {
	if err := w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(b)), Mode: int64(mode), ModTime: t}); err != nil {
		return err
	}
	_, err := w.tw.Write(b)
	w.files++
	return err
}

type generated struct {
	name string
	data []byte
}

// hostReports are files Pylon writes into the copy: what's installed, the
// Proxmox version, storage and disk layout, and how to restore.
func (x *LocalExecutor) hostReports(ctx context.Context, node string, t time.Time, paths []string) []generated {
	var out []generated
	run := func(name string, argv ...string) {
		if x.HostRoot != "" { // demo and tests: no real system to ask
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		b, err := exec.CommandContext(cctx, argv[0], argv[1:]...).Output()
		if err == nil && len(b) > 0 {
			out = append(out, generated{"pylon/" + name, b})
		}
	}
	run("packages.txt", "dpkg-query", "-W", "-f", "${Package}\t${Version}\n")
	run("apt-manual.txt", "apt-mark", "showmanual")
	run("pveversion.txt", "pveversion", "-v")
	run("lsblk.json", "lsblk", "--json", "-o", "NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT,MODEL,SERIAL,UUID")
	run("zpool-status.txt", "zpool", "status")
	run("pvs.txt", "pvs")
	run("ip-addr.txt", "ip", "-br", "addr")
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	info, _ := json.MarshalIndent(map[string]any{"node": node, "created": t.UTC(), "pylonVersion": Version, "paths": sorted}, "", "  ")
	out = append(out, generated{"pylon/info.json", info}, generated{"pylon/RESTORE.md", []byte(strings.ReplaceAll(restoreGuide, "{node}", node))})
	return out
}

const restoreGuide = `# Rebuilding {node} from this copy

This archive holds {node}'s configuration as it was, not its guests: restore
those from their S3 backups after the node is back.

1. Decrypt and unpack it somewhere safe (not over /):

       age -d -i key.txt pylon-host-{node}-….tar.gz.age | tar -xz -C /root/host-copy
       # or with a passphrase: age -d pylon-host-….tar.gz.age | tar -xz -C /root/host-copy

2. Install Proxmox VE with the same version (pylon/pveversion.txt), host name
   and IP address (etc/hostname, etc/hosts, etc/network/interfaces).

3. Copy back, checking each file before you do:
   - etc/network/interfaces, etc/hosts, etc/resolv.conf, then: ifreload -a
   - etc/apt/sources.list(.d), then: apt update
   - etc/ssh/ssh_host_* (so clients still trust the node), then: systemctl restart ssh
   - etc/modules, etc/modprobe.d, etc/kernel/cmdline, etc/default/grub for
     PCI passthrough, then: update-initramfs -u && proxmox-boot-tool refresh

4. Packages you had added: compare pylon/apt-manual.txt with apt-mark showmanual.

5. /etc/pve:
   - A single node: stop the cluster services (systemctl stop pve-cluster),
     start pmxcfs in local mode (pmxcfs -l), copy back storage.cfg, user.cfg,
     datacenter.cfg, firewall/, qemu-server/ and lxc/ configs you need, then
     killall pmxcfs && systemctl start pve-cluster.
   - In a cluster, the other nodes already hold /etc/pve: join the rebuilt
     node to the cluster instead and copy back only its own nodes/{node}/ files
     if needed. Don't copy corosync.conf or authkey by hand.

6. Disks and storage: check pylon/lsblk.json, pylon/zpool-status.txt and
   pylon/pvs.txt, import ZFS pools (zpool import) or reattach volume groups,
   and compare etc/fstab.

7. Install Pylon, stop it (systemctl stop pylon), copy back
   var/lib/pylon/config.json and var/lib/pylon/secret.key (its settings, with
   your S3 keys encrypted by that key; keep both files 0600), start it, then
   restore guests from S3.
`
