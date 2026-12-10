package s3store

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

// SMB shares are mounted by Pylon with mount.cifs (cifs-utils, installed on
// Proxmox VE because it supports CIFS storage), under SMBMountRoot, one
// mount per share and account. A mount is reused while it lasts and made
// again when it's gone (after a reboot, or the server dropped it).

// SMBMountRoot is where shares are mounted. Tests and demo mode change it.
var SMBMountRoot = "/run/pylon/smb"

// MountSMB mounts t's share and returns the folder it's on. Demo mode and
// tests replace it, since mounting needs root and a real server.
var MountSMB = mountCIFS

var shareRE = regexp.MustCompile(`^//[^/\s]+/[^/\s][^\s]*$`)

// NormalizeShare turns \\server\share or smb://server/share into //server/share.
func NormalizeShare(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "smb:")
	s = strings.ReplaceAll(s, `\`, "/")
	if !strings.HasPrefix(s, "//") {
		s = "//" + strings.TrimLeft(s, "/")
	}
	return strings.TrimRight(s, "/")
}

// ValidShare reports whether s is //server/share.
func ValidShare(s string) bool { return shareRE.MatchString(s) }

var smbMu sync.Mutex

// smbDir is the mount point for a share, account and password: a change to
// any of them gets a fresh mount.
func smbDir(t config.Target) string {
	h := sha256.Sum256([]byte(strings.Join([]string{t.Share, t.Domain, t.AccessKey, t.SecretKey, t.SMBVersion}, "\x00")))
	return filepath.Join(SMBMountRoot, hex.EncodeToString(h[:8]))
}

func mounted(dir string) bool {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 1 && strings.ReplaceAll(fields[1], `\040`, " ") == dir {
			return true
		}
	}
	return false
}

func mountCIFS(ctx context.Context, t config.Target) (string, error) {
	share := NormalizeShare(t.Share)
	if !ValidShare(share) {
		return "", fmt.Errorf("the share should look like //server/share, not %q", t.Share)
	}
	t.Share = share
	dir := smbDir(t)
	smbMu.Lock()
	defer smbMu.Unlock()
	if mounted(dir) {
		return dir, nil
	}
	if _, err := exec.LookPath("mount.cifs"); err != nil {
		return "", errors.New("mount.cifs isn't installed on this node (apt install cifs-utils)")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// The password goes in a credentials file (0600, removed after
	// mounting), never on the command line where ps would show it.
	cred, err := os.CreateTemp(SMBMountRoot, ".cred-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(cred.Name())
	fmt.Fprintf(cred, "username=%s\npassword=%s\n", t.AccessKey, t.SecretKey)
	if t.Domain != "" {
		fmt.Fprintf(cred, "domain=%s\n", t.Domain)
	}
	cred.Close()
	opts := "credentials=" + cred.Name() + ",uid=0,gid=0,file_mode=0640,dir_mode=0750,noserverino,soft"
	if t.AccessKey == "" {
		opts = "guest,uid=0,gid=0,file_mode=0640,dir_mode=0750,noserverino,soft"
	}
	if v := strings.TrimSpace(t.SMBVersion); v != "" {
		opts += ",vers=" + v
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "mount", "-t", "cifs", share, dir, "-o", opts).CombinedOutput()
	if err != nil {
		_ = os.Remove(dir)
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("couldn't mount %s: %s", share, smbHint(msg))
	}
	return dir, nil
}

// smbHint adds a plain explanation to mount.cifs's usual errors.
func smbHint(msg string) string {
	switch {
	case strings.Contains(msg, "error(13)"):
		return msg + " (wrong user name or password, or no access to the share)"
	case strings.Contains(msg, "error(2)"):
		return msg + " (no such share on that server)"
	case strings.Contains(msg, "error(112)") || strings.Contains(msg, "error(115)") || strings.Contains(msg, "error(113)"):
		return msg + " (the server didn't answer: check its address and that port 445 is open)"
	case strings.Contains(msg, "error(95)"):
		return msg + " (the server doesn't support that SMB version: try 3.0 or 2.1)"
	}
	return msg
}
