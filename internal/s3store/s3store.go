// Package s3store stores vzdump archives in any S3-compatible bucket.
//
// Layout inside the bucket (under the target's optional prefix):
//
//	<node>/<qemu|lxc>/<vmid>/vzdump-<type>-<vmid>-<YYYY_MM_DD-HH_MM_SS>.<ext>[.age]
//	<same key>.manifest.json   small sidecar with checksum, guest name, notes
//
// Everything needed to list backups is in the key, so listing is one
// ListObjects call and works on every provider (AWS, R2, B2, Wasabi, MinIO...).
package s3store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/pylon-ve/pylon/internal/config"
)

const TimeLayout = "2006_01_02-15_04_05"

type Store struct {
	t  config.Target
	be backend
}

// New opens a target's store. An SMB target is mounted first if it isn't
// already, so New may take a few seconds for one.
func New(t config.Target) (*Store, error) {
	return NewContext(context.Background(), t)
}

// NewContext is New with a context for mounting an SMB share.
func NewContext(ctx context.Context, t config.Target) (*Store, error) {
	switch t.KindOf() {
	case config.TargetFolder:
		p := filepath.Clean(strings.TrimSpace(t.Path))
		if !filepath.IsAbs(p) || p == "/" {
			return nil, errors.New("the folder must be a full path, such as /mnt/backups")
		}
		return &Store{t: t, be: &dirBackend{root: p, what: "folder"}}, nil
	case config.TargetSMB:
		dir, err := MountSMB(ctx, t)
		if err != nil {
			return nil, err
		}
		return &Store{t: t, be: &dirBackend{root: dir, what: "mount of " + NormalizeShare(t.Share) + " at"}}, nil
	case config.TargetS3:
	default:
		return nil, fmt.Errorf("unknown target kind %q", t.Kind)
	}
	if t.Endpoint == "" || t.Bucket == "" {
		return nil, errors.New("endpoint and bucket are required")
	}
	ep := strings.TrimPrefix(strings.TrimPrefix(t.Endpoint, "https://"), "http://")
	ep = strings.TrimRight(ep, "/")
	lookup := minio.BucketLookupAuto
	if t.PathStyle {
		lookup = minio.BucketLookupPath
	}
	cli, err := minio.New(ep, &minio.Options{
		Creds:        credentials.NewStaticV4(t.AccessKey, t.SecretKey, ""),
		Secure:       t.UseSSL,
		Region:       t.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	mb := t.PartSizeMB
	if mb <= 0 {
		mb = 64
	}
	return &Store{t: t, be: &s3backend{cli: cli, bucket: t.Bucket, partSize: uint64(mb) << 20, storageClass: t.StorageClass}}, nil
}

func (s *Store) key(rel string) string {
	p := strings.Trim(s.t.Prefix, "/")
	if p == "" {
		return rel
	}
	return p + "/" + rel
}

func (s *Store) rel(key string) string {
	p := strings.Trim(s.t.Prefix, "/")
	if p == "" {
		return key
	}
	return strings.TrimPrefix(key, p+"/")
}

// Test checks the target is reachable and writable by writing and removing
// a small file.
func (s *Store) Test(ctx context.Context) error {
	if err := s.be.test(ctx); err != nil {
		return err
	}
	k := s.key(".pylon-write-test")
	if _, err := s.be.put(ctx, k, strings.NewReader("ok"), 2, "text/plain"); err != nil {
		return fmt.Errorf("write test failed: %w", err)
	}
	if err := s.be.remove(ctx, k); err != nil {
		return fmt.Errorf("delete test failed: %w", err)
	}
	return nil
}

// Backup describes one archive in the bucket.
type Backup struct {
	Key       string    `json:"key"` // relative to the target prefix
	Node      string    `json:"node"`
	Type      string    `json:"type"`
	VMID      int       `json:"vmid"`
	Time      time.Time `json:"time"`
	Size      int64     `json:"size"`
	Encrypted bool      `json:"encrypted"`
	Format    string    `json:"format"` // vma.zst, tar.zst ...
}

type Manifest struct {
	Key        string    `json:"key"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	GuestName  string    `json:"guestName"`
	Notes      string    `json:"notes,omitempty"`
	Job        string    `json:"job,omitempty"`
	Node       string    `json:"node"`
	Encryption string    `json:"encryption,omitempty"` // "", "age-x25519", "age-scrypt"
	Created    time.Time `json:"created"`
	Duration   float64   `json:"durationSeconds"`
	Pylon      string    `json:"pylonVersion"`
}

var nameRE = regexp.MustCompile(`^vzdump-(qemu|lxc)-(\d+)-(\d{4}_\d{2}_\d{2}-\d{2}_\d{2}_\d{2})\.(.+?)(\.age)?$`)

// ParseKey extracts guest info from a relative key. ok=false for non-archive objects.
func ParseKey(rel string) (Backup, bool) {
	if strings.HasSuffix(rel, ".manifest.json") {
		return Backup{}, false
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 4 {
		return Backup{}, false
	}
	m := nameRE.FindStringSubmatch(parts[len(parts)-1])
	if m == nil {
		return Backup{}, false
	}
	vmid, _ := strconv.Atoi(m[2])
	ts, err := time.ParseInLocation(TimeLayout, m[3], time.UTC)
	if err != nil {
		return Backup{}, false
	}
	return Backup{
		Key: rel, Node: parts[len(parts)-4], Type: m[1], VMID: vmid, Time: ts,
		Encrypted: m[5] != "", Format: m[4],
	}, true
}

// ArchiveKey builds the relative key for a new archive.
func ArchiveKey(node, typ string, vmid int, t time.Time, format string, encrypted bool) string {
	name := fmt.Sprintf("vzdump-%s-%d-%s.%s", typ, vmid, t.UTC().Format(TimeLayout), format)
	if encrypted {
		name += ".age"
	}
	return path.Join(node, typ, strconv.Itoa(vmid), name)
}

// Upload streams r to the target (to S3 as a multipart upload of unknown length).
func (s *Store) Upload(ctx context.Context, rel string, r io.Reader) (int64, error) {
	return s.be.put(ctx, s.key(rel), r, -1, "application/octet-stream")
}

func (s *Store) PutManifest(ctx context.Context, m Manifest) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	_, err := s.be.put(ctx, s.key(m.Key+".manifest.json"), bytes.NewReader(b), int64(len(b)), "application/json")
	return err
}

func (s *Store) GetManifest(ctx context.Context, rel string) (*Manifest, error) {
	obj, _, err := s.be.get(ctx, s.key(rel+".manifest.json"))
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(obj, 1<<20)).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// List returns every archive, newest first. node may be "" for all nodes.
func (s *Store) List(ctx context.Context, node string) ([]Backup, error) {
	prefix := ""
	if node != "" {
		prefix = node + "/"
	}
	objs, err := s.be.list(ctx, s.key(prefix))
	if err != nil {
		return nil, err
	}
	var out []Backup
	for _, obj := range objs {
		b, ok := ParseKey(s.rel(obj.Key))
		if !ok {
			continue
		}
		b.Size = obj.Size
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

func (s *Store) Open(ctx context.Context, rel string) (io.ReadCloser, int64, error) {
	return s.be.get(ctx, s.key(rel))
}

// Delete removes an archive and its manifest.
func (s *Store) Delete(ctx context.Context, rel string) error {
	if _, ok := ParseKey(rel); !ok {
		return fmt.Errorf("not a backup archive: %s", rel)
	}
	if err := s.be.remove(ctx, s.key(rel)); err != nil {
		return err
	}
	_ = s.be.remove(ctx, s.key(rel+".manifest.json"))
	return nil
}
