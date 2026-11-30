package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/pve"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// LibrarySpec moves one ISO image or container template between a node's
// storage and the target's library. It runs on that node.
type LibrarySpec struct {
	Op      string        `json:"op"` // upload (node → S3) | download (S3 → node)
	Node    string        `json:"node"`
	Target  config.Target `json:"target"`
	Kind    string        `json:"kind"` // iso | vztmpl
	Name    string        `json:"name"`
	Storage string        `json:"storage"` // Proxmox storage on the node
	// SHA256 is what a download must match (from the library manifest).
	SHA256    string   `json:"sha256,omitempty"`
	Overwrite bool     `json:"overwrite,omitempty"`
	Auth      pve.Auth `json:"auth"`
}

type LibraryResult struct {
	Key      string  `json:"key"`
	Path     string  `json:"path"`
	Bytes    int64   `json:"bytes"`
	SHA256   string  `json:"sha256"`
	Duration float64 `json:"durationSeconds"`
}

// contentDir is where Proxmox keeps each content type inside a storage.
var contentDir = map[string]string{"iso": "template/iso", "vztmpl": "template/cache"}

// storagePath returns the local folder of a directory-like storage (dir, NFS,
// CIFS, CephFS…) for a content type.
func (x *LocalExecutor) storagePath(ctx context.Context, auth pve.Auth, storage, kind string) (string, error) {
	var sc struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := x.PVE.Do(ctx, auth, "GET", "/storage/"+storage, nil, &sc); err != nil {
		return "", fmt.Errorf("storage %s: %w", storage, err)
	}
	if sc.Path == "" {
		return "", fmt.Errorf("storage %s (%s) has no local folder, so it can't hold ISO images or templates from Pylon", storage, sc.Type)
	}
	return filepath.Join(sc.Path, contentDir[kind]), nil
}

// Library uploads a file from this node's storage to the library, or
// downloads one from the library into it.
func (x *LocalExecutor) Library(ctx context.Context, spec LibrarySpec, ev Events) (LibraryResult, error) {
	pc := x.Conf()
	key, err := s3store.LibraryKey(spec.Kind, spec.Name)
	if err != nil {
		return LibraryResult{}, err
	}
	store, err := s3store.New(spec.Target)
	if err != nil {
		return LibraryResult{}, err
	}
	dir, err := x.storagePath(ctx, spec.Auth, spec.Storage, spec.Kind)
	if err != nil {
		return LibraryResult{}, err
	}
	local := filepath.Join(dir, spec.Name)
	start := time.Now()

	switch spec.Op {
	case "upload":
		f, err := os.Open(local)
		if err != nil {
			return LibraryResult{}, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return LibraryResult{}, err
		}
		ev.Logf("▶ %s (%s) from %s:%s → %s", spec.Name, HumanBytes(st.Size()), pc.Node, spec.Storage, key)
		h := sha256.New()
		src := &countingReader{r: io.TeeReader(ctxReader{ctx, f}, h), add: ev.AddBytes}
		size, err := store.Upload(ctx, key, src)
		if err != nil {
			return LibraryResult{}, err
		}
		res := LibraryResult{Key: key, Path: local, Bytes: size, SHA256: hex.EncodeToString(h.Sum(nil)), Duration: time.Since(start).Seconds()}
		m := s3store.FileManifest{Key: key, Kind: spec.Kind, Name: spec.Name, SHA256: res.SHA256, Size: size, Node: pc.Node,
			Storage: spec.Storage, Created: start.UTC(), Duration: res.Duration, Pylon: Version}
		if err := store.PutFileManifest(ctx, m); err != nil {
			ev.Logf("   warning: manifest not written: %v", err)
		}
		ev.Logf("✓ %s uploaded: %s, SHA-256 %s", spec.Name, HumanBytes(size), res.SHA256[:16]+"…")
		return res, nil

	case "download":
		if _, err := os.Stat(local); err == nil && !spec.Overwrite {
			return LibraryResult{}, fmt.Errorf("%s is already on %s:%s; tick Replace to overwrite it", spec.Name, pc.Node, spec.Storage)
		}
		obj, size, err := store.Open(ctx, key)
		if err != nil {
			return LibraryResult{}, err
		}
		defer obj.Close()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return LibraryResult{}, err
		}
		// Download next to the final name; Proxmox doesn't list hidden files,
		// so a half-written file never shows up as usable.
		part := filepath.Join(dir, "."+spec.Name+".pylon-part")
		f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return LibraryResult{}, err
		}
		defer os.Remove(part)
		ev.Logf("▶ %s (%s) → %s:%s", key, HumanBytes(size), pc.Node, spec.Storage)
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h), &countingReader{r: ctxReader{ctx, obj}, add: ev.AddBytes})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return LibraryResult{}, fmt.Errorf("download: %w", err)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if spec.SHA256 != "" && sum != spec.SHA256 {
			return LibraryResult{}, fmt.Errorf("checksum mismatch: the library says %s, the download is %s; nothing was saved", spec.SHA256, sum)
		}
		if spec.SHA256 == "" {
			ev.Logf("   no manifest in the library, so the download couldn't be checked against a checksum")
		}
		if err := os.Rename(part, local); err != nil {
			return LibraryResult{}, err
		}
		ev.Logf("✓ %s saved to %s (%s, SHA-256 checked)", spec.Name, local, HumanBytes(n))
		return LibraryResult{Key: key, Path: local, Bytes: n, SHA256: sum, Duration: time.Since(start).Seconds()}, nil
	}
	return LibraryResult{}, fmt.Errorf("unknown library operation %q", spec.Op)
}

// ctxReader stops a copy when ctx is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Recipient is the age recipient (and its manifest name) for a job's
// encryption settings; nil when the job doesn't encrypt.
func Recipient(job config.Job) (age.Recipient, string, error) { return recipient(job) }

// Identity turns an age private key or a passphrase into an age identity.
func Identity(privateKey, passphrase string) (age.Identity, error) {
	if strings.TrimSpace(privateKey) != "" {
		return age.ParseX25519Identity(strings.TrimSpace(privateKey))
	}
	if passphrase != "" {
		return age.NewScryptIdentity(passphrase)
	}
	return nil, errors.New("give the age private key or the passphrase")
}
