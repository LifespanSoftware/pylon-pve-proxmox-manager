package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// A target stores its files in one of three places, all with the same
// layout: an S3 bucket, a folder on the node (a local disk or anything
// already mounted), or an SMB share that Pylon mounts itself. The rest of
// Pylon only sees Store, so retention, checks, restores and the library work
// the same on all three.

// object is one stored file, keyed by its full key (prefix included).
type object struct {
	Key     string
	Size    int64
	ModTime time.Time
}

type backend interface {
	put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (int64, error)
	get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	remove(ctx context.Context, key string) error
	// list returns every object whose key starts with prefix.
	list(ctx context.Context, prefix string) ([]object, error)
	// exists reports whether key is there; a missing key is not an error.
	exists(ctx context.Context, key string) (bool, error)
	// test checks the place is reachable and writable.
	test(ctx context.Context) error
}

// ---- S3 ----

type s3backend struct {
	cli          *minio.Client
	bucket       string
	partSize     uint64
	storageClass string
}

func (b *s3backend) put(ctx context.Context, key string, r io.Reader, size int64, ct string) (int64, error) {
	opts := minio.PutObjectOptions{ContentType: ct}
	if size < 0 {
		opts.PartSize = b.partSize
		opts.StorageClass = b.storageClass
		// Not all providers implement CRC checksums on multipart; MD5 per part is universal.
		opts.SendContentMd5 = true
	}
	info, err := b.cli.PutObject(ctx, b.bucket, key, r, size, opts)
	if err != nil {
		return 0, err
	}
	return info.Size, nil
}

func (b *s3backend) get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	obj, err := b.cli.GetObject(ctx, b.bucket, key, minio.GetObjectOptions{})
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

func (b *s3backend) remove(ctx context.Context, key string) error {
	return b.cli.RemoveObject(ctx, b.bucket, key, minio.RemoveObjectOptions{})
}

func (b *s3backend) list(ctx context.Context, prefix string) ([]object, error) {
	var out []object
	for o := range b.cli.ListObjects(ctx, b.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, object{Key: o.Key, Size: o.Size, ModTime: o.LastModified.UTC()})
	}
	return out, nil
}

func (b *s3backend) exists(ctx context.Context, key string) (bool, error) {
	_, err := b.cli.StatObject(ctx, b.bucket, key, minio.StatObjectOptions{})
	if err == nil {
		return true, nil
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" || minio.ToErrorResponse(err).StatusCode == 404 {
		return false, nil
	}
	return false, err
}

func (b *s3backend) test(ctx context.Context) error {
	ok, err := b.cli.BucketExists(ctx, b.bucket)
	if err != nil {
		return fmt.Errorf("cannot reach bucket: %w", err)
	}
	if !ok {
		return fmt.Errorf("bucket %q does not exist", b.bucket)
	}
	return nil
}

// ---- a folder (local disk, an existing mount, or Pylon's SMB mount) ----

type dirBackend struct {
	root string // absolute, must already exist
	what string // "folder" or "share", for messages
}

// partial files being written end in this, and are never listed.
const partialSuffix = ".pylon-partial"

func (d *dirBackend) path(key string) (string, error) {
	clean := path.Clean("/" + key)
	if clean == "/" || strings.Contains(key, "..") || strings.HasSuffix(clean, partialSuffix) {
		return "", fmt.Errorf("invalid file name %q", key)
	}
	return filepath.Join(d.root, filepath.FromSlash(clean)), nil
}

// ready refuses to write when the folder is missing, so an unplugged disk or
// a lost mount never fills up the node's own disk under an empty mount point.
func (d *dirBackend) ready() error {
	st, err := os.Stat(d.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the %s %s doesn't exist (is the disk or share mounted?)", d.what, d.root)
		}
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s isn't a folder", d.root)
	}
	return nil
}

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

func (d *dirBackend) put(ctx context.Context, key string, r io.Reader, _ int64, _ string) (int64, error) {
	if err := d.ready(); err != nil {
		return 0, err
	}
	p, err := d.path(key)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return 0, err
	}
	tmp := p + partialSuffix
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, ctxReader{ctx, r})
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	return n, nil
}

func (d *dirBackend) get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (d *dirBackend) remove(_ context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Tidy empty folders left behind (a guest with no backups left), but
	// never the target's own folder.
	for dir := filepath.Dir(p); dir != d.root && strings.HasPrefix(dir, d.root+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func (d *dirBackend) list(ctx context.Context, prefix string) ([]object, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	// Walk from the deepest folder the prefix names, then filter by prefix.
	start := d.root
	if i := strings.LastIndexByte(prefix, '/'); i > 0 {
		p, err := d.path(prefix[:i])
		if err != nil {
			return nil, err
		}
		start = p
	}
	var out []object
	err := filepath.WalkDir(start, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if e.IsDir() || strings.HasSuffix(p, partialSuffix) {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return nil
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		out = append(out, object{Key: key, Size: info.Size(), ModTime: info.ModTime().UTC()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}

func (d *dirBackend) exists(_ context.Context, key string) (bool, error) {
	p, err := d.path(key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (d *dirBackend) test(context.Context) error { return d.ready() }
