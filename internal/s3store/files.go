package s3store

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// Besides guest backups, a target holds two other kinds of files, each with
// a <key>.manifest.json sidecar like archives:
//
//	library/iso/<file>.iso                  install media (ISO library)
//	library/vztmpl/<file>.tar.zst           container templates
//	hosts/<node>/pylon-host-<node>-<YYYY_MM_DD-HH_MM_SS>.tar.gz[.age]   host config
//
// Neither matches the vzdump name pattern, so List never returns them.

// LibraryKinds are the Proxmox content types the library holds.
var LibraryKinds = []string{"iso", "vztmpl"}

// FileManifest describes a library file or host config copy.
type FileManifest struct {
	Key        string    `json:"key"`
	Kind       string    `json:"kind"` // iso | vztmpl | host
	Name       string    `json:"name"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Node       string    `json:"node"`
	Storage    string    `json:"storage,omitempty"`
	Encryption string    `json:"encryption,omitempty"`
	Created    time.Time `json:"created"`
	Duration   float64   `json:"durationSeconds"`
	Pylon      string    `json:"pylonVersion"`
	Files      int       `json:"files,omitempty"` // host config: files in the archive
}

// File is one library file or host config copy in the bucket.
type File struct {
	Key       string        `json:"key"`
	Kind      string        `json:"kind"`
	Name      string        `json:"name"`
	Node      string        `json:"node,omitempty"`
	Time      time.Time     `json:"time"`
	Size      int64         `json:"size"`
	Encrypted bool          `json:"encrypted"`
	Manifest  *FileManifest `json:"manifest,omitempty"`
}

// safeName: a plain file name, no folders, nothing hidden.
var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,254}$`)

// ValidFileName reports whether name can be a library file name.
func ValidFileName(name string) bool {
	return safeName.MatchString(name) && !strings.Contains(name, "..")
}

// LibraryKey is where a library file lives.
func LibraryKey(kind, name string) (string, error) {
	if kind != "iso" && kind != "vztmpl" {
		return "", fmt.Errorf("unknown library kind %q", kind)
	}
	if !ValidFileName(name) {
		return "", fmt.Errorf("%q isn't a valid file name", name)
	}
	return "library/" + kind + "/" + name, nil
}

// ParseLibraryKey reads kind and name from a library key.
func ParseLibraryKey(rel string) (kind, name string, ok bool) {
	parts := strings.Split(rel, "/")
	if len(parts) != 3 || parts[0] != "library" || strings.HasSuffix(rel, ".manifest.json") {
		return "", "", false
	}
	if (parts[1] != "iso" && parts[1] != "vztmpl") || !ValidFileName(parts[2]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

var hostRE = regexp.MustCompile(`^pylon-host-(.+)-(\d{4}_\d{2}_\d{2}-\d{2}_\d{2}_\d{2})\.tar\.gz(\.age)?$`)

// HostKey is where a node's host config copy taken at t lives.
func HostKey(node string, t time.Time, encrypted bool) string {
	name := fmt.Sprintf("pylon-host-%s-%s.tar.gz", node, t.UTC().Format(TimeLayout))
	if encrypted {
		name += ".age"
	}
	return path.Join("hosts", node, name)
}

// ParseHostKey reads a host config key.
func ParseHostKey(rel string) (File, bool) {
	parts := strings.Split(rel, "/")
	if len(parts) != 3 || parts[0] != "hosts" {
		return File{}, false
	}
	m := hostRE.FindStringSubmatch(parts[2])
	if m == nil || m[1] != parts[1] {
		return File{}, false
	}
	t, err := time.ParseInLocation(TimeLayout, m[2], time.UTC)
	if err != nil {
		return File{}, false
	}
	return File{Key: rel, Kind: "host", Name: parts[2], Node: parts[1], Time: t, Encrypted: m[3] != ""}, true
}

// ListLibrary returns the library's files (kind "" for both), by name.
func (s *Store) ListLibrary(ctx context.Context, kind string) ([]File, error) {
	prefix := "library/"
	if kind != "" {
		prefix += kind + "/"
	}
	var out []File
	for obj := range s.cli.ListObjects(ctx, s.t.Bucket, minio.ListObjectsOptions{Prefix: s.key(prefix), Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		k, name, ok := ParseLibraryKey(s.rel(obj.Key))
		if !ok {
			continue
		}
		out = append(out, File{Key: s.rel(obj.Key), Kind: k, Name: name, Time: obj.LastModified.UTC(), Size: obj.Size})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// ListHosts returns host config copies (node "" for every node), newest first.
func (s *Store) ListHosts(ctx context.Context, node string) ([]File, error) {
	prefix := "hosts/"
	if node != "" {
		prefix += node + "/"
	}
	var out []File
	for obj := range s.cli.ListObjects(ctx, s.t.Bucket, minio.ListObjectsOptions{Prefix: s.key(prefix), Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		f, ok := ParseHostKey(s.rel(obj.Key))
		if !ok {
			continue
		}
		f.Size = obj.Size
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

func (s *Store) PutFileManifest(ctx context.Context, m FileManifest) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	_, err := s.cli.PutObject(ctx, s.t.Bucket, s.key(m.Key+".manifest.json"), strings.NewReader(string(b)), int64(len(b)),
		minio.PutObjectOptions{ContentType: "application/json"})
	return err
}

func (s *Store) GetFileManifest(ctx context.Context, rel string) (*FileManifest, error) {
	obj, err := s.cli.GetObject(ctx, s.t.Bucket, s.key(rel+".manifest.json"), minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	var m FileManifest
	if err := json.NewDecoder(obj).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// DeleteFile removes a library file or host config copy and its manifest.
func (s *Store) DeleteFile(ctx context.Context, rel string) error {
	_, _, isLib := ParseLibraryKey(rel)
	_, isHost := ParseHostKey(rel)
	if !isLib && !isHost {
		return fmt.Errorf("not a library file or host config copy: %s", rel)
	}
	if err := s.cli.RemoveObject(ctx, s.t.Bucket, s.key(rel), minio.RemoveObjectOptions{}); err != nil {
		return err
	}
	_ = s.cli.RemoveObject(ctx, s.t.Bucket, s.key(rel+".manifest.json"), minio.RemoveObjectOptions{})
	return nil
}

// Exists reports whether an object is in the bucket.
func (s *Store) Exists(ctx context.Context, rel string) (bool, error) {
	_, err := s.cli.StatObject(ctx, s.t.Bucket, s.key(rel), minio.StatObjectOptions{})
	if err == nil {
		return true, nil
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" || minio.ToErrorResponse(err).StatusCode == 404 {
		return false, nil
	}
	return false, err
}
