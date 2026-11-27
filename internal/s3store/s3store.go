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
	t   config.Target
	cli *minio.Client
}

func New(t config.Target) (*Store, error) {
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
	return &Store{t: t, cli: cli}, nil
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

// Test checks credentials and write access by writing and removing a small object.
func (s *Store) Test(ctx context.Context) error {
	ok, err := s.cli.BucketExists(ctx, s.t.Bucket)
	if err != nil {
		return fmt.Errorf("cannot reach bucket: %w", err)
	}
	if !ok {
		return fmt.Errorf("bucket %q does not exist", s.t.Bucket)
	}
	k := s.key(".pylon-write-test")
	if _, err := s.cli.PutObject(ctx, s.t.Bucket, k, strings.NewReader("ok"), 2, minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("write test failed: %w", err)
	}
	if err := s.cli.RemoveObject(ctx, s.t.Bucket, k, minio.RemoveObjectOptions{}); err != nil {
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

func (s *Store) partSize() uint64 {
	mb := s.t.PartSizeMB
	if mb <= 0 {
		mb = 64
	}
	return uint64(mb) << 20
}

// Upload streams r to the bucket as a multipart upload of unknown length.
func (s *Store) Upload(ctx context.Context, rel string, r io.Reader) (int64, error) {
	info, err := s.cli.PutObject(ctx, s.t.Bucket, s.key(rel), r, -1, minio.PutObjectOptions{
		ContentType:  "application/octet-stream",
		PartSize:     s.partSize(),
		StorageClass: s.t.StorageClass,
		// Not all providers implement CRC checksums on multipart; MD5 per part is universal.
		SendContentMd5: true,
	})
	if err != nil {
		return 0, err
	}
	return info.Size, nil
}

func (s *Store) PutManifest(ctx context.Context, m Manifest) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	_, err := s.cli.PutObject(ctx, s.t.Bucket, s.key(m.Key+".manifest.json"), bytes.NewReader(b), int64(len(b)),
		minio.PutObjectOptions{ContentType: "application/json"})
	return err
}

func (s *Store) GetManifest(ctx context.Context, rel string) (*Manifest, error) {
	obj, err := s.cli.GetObject(ctx, s.t.Bucket, s.key(rel+".manifest.json"), minio.GetObjectOptions{})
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
	var out []Backup
	for obj := range s.cli.ListObjects(ctx, s.t.Bucket, minio.ListObjectsOptions{Prefix: s.key(prefix), Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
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
	obj, err := s.cli.GetObject(ctx, s.t.Bucket, s.key(rel), minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, err
	}
	st, err := obj.Stat()
	if err != nil {
		obj.Close()
		return nil, 0, err
	}
	return obj, st.Size, nil
}

// Delete removes an archive and its manifest.
func (s *Store) Delete(ctx context.Context, rel string) error {
	if _, ok := ParseKey(rel); !ok {
		return fmt.Errorf("not a backup archive: %s", rel)
	}
	if err := s.cli.RemoveObject(ctx, s.t.Bucket, s.key(rel), minio.RemoveObjectOptions{}); err != nil {
		return err
	}
	_ = s.cli.RemoveObject(ctx, s.t.Bucket, s.key(rel+".manifest.json"), minio.RemoveObjectOptions{})
	return nil
}
