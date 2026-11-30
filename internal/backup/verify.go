package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// Verification reads a backup back from S3 without restoring it and checks,
// in one pass over the download:
//  1. the stored file is whole: its size and SHA-256 match the manifest
//     written when it was uploaded (catches truncated uploads and bucket
//     corruption);
//  2. it decrypts, when Pylon has the key (age authenticates every chunk, so
//     this also proves the plaintext is unaltered);
//  3. it decompresses to the end, and the archive inside is well formed: a
//     tar's entries read through (containers), or a VMA's header and every
//     extent (VMs).
// A backup encrypted to an age public key can only get step 1 unless the
// private key is given for that check; lzo archives skip step 3.

// Verification result levels.
const (
	VerifyOK      = "ok"      // every step passed
	VerifyPartial = "partial" // what could be checked passed; some couldn't be (no key, lzo)
	VerifyFailed  = "failed"
)

type Verification struct {
	Key      string    `json:"key"`
	Status   string    `json:"status"` // ok | partial | failed
	Checked  time.Time `json:"checked"`
	Bytes    int64     `json:"bytes"`
	Detail   string    `json:"detail"`          // what was checked, in words
	Error    string    `json:"error,omitempty"` // why it failed
	Duration float64   `json:"durationSeconds"`
}

// VerifyKey is how a caller unlocks encrypted archives for the content check.
type VerifyKey struct {
	Identity   string // AGE-SECRET-KEY-1…
	Passphrase string
}

func (k VerifyKey) identity() (age.Identity, error) {
	switch {
	case strings.TrimSpace(k.Identity) != "":
		return age.ParseX25519Identity(strings.TrimSpace(k.Identity))
	case k.Passphrase != "":
		return age.NewScryptIdentity(k.Passphrase)
	}
	return nil, nil
}

// hashingReader hashes and counts everything read through it.
type hashingReader struct {
	r   io.Reader
	h   io.Writer
	n   int64
	add func(int64)
}

func (x *hashingReader) Read(p []byte) (int, error) {
	n, err := x.r.Read(p)
	if n > 0 {
		x.h.Write(p[:n])
		x.n += int64(n)
		if x.add != nil {
			x.add(int64(n))
		}
	}
	return n, err
}

// VerifyArchive checks one backup. It never returns an error: problems are
// in the result.
func VerifyArchive(ctx context.Context, store *s3store.Store, key string, k VerifyKey, ev Events) Verification {
	start := time.Now()
	v := Verification{Key: key, Checked: start.UTC()}
	fail := func(format string, a ...any) Verification {
		v.Status, v.Error = VerifyFailed, fmt.Sprintf(format, a...)
		v.Duration = time.Since(start).Seconds()
		return v
	}
	b, ok := s3store.ParseKey(key)
	if !ok {
		return fail("not a backup archive")
	}
	m, merr := store.GetManifest(ctx, key)
	obj, size, err := store.Open(ctx, key)
	if err != nil {
		return fail("can't download it: %v", err)
	}
	defer obj.Close()
	h := sha256.New()
	hr := &hashingReader{r: obj, h: h, add: ev.AddBytes}

	var notes, gaps []string
	var src io.Reader = hr
	if b.Encrypted {
		id, err := k.identity()
		if err != nil {
			return fail("the decryption key isn't valid: %v", err)
		}
		if id == nil {
			gaps = append(gaps, "contents not checked: it's encrypted with a public key, and checking inside needs the private key")
			src = nil
		} else {
			dr, err := age.Decrypt(hr, id)
			if err != nil {
				return fail("can't decrypt it with the key given: %v", err)
			}
			src = dr
			notes = append(notes, "decrypts")
		}
	}

	if src != nil {
		inner, what, err := decompressor(src, b.Format)
		if err != nil {
			return fail("%v", err)
		}
		if inner == nil {
			gaps = append(gaps, "contents not checked: "+what)
		} else {
			if what != "" {
				notes = append(notes, what)
			}
			structure, err := checkStructure(inner, b.Type)
			if err != nil {
				return fail("%v", err)
			}
			notes = append(notes, structure)
			// The decompressor must reach a clean end, too.
			if _, err := io.Copy(io.Discard, inner); err != nil {
				return fail("the data after the archive's end doesn't decompress: %v", err)
			}
			if c, ok := inner.(io.Closer); ok {
				_ = c.Close()
			}
		}
	}
	// Read whatever is left, so the checksum covers the whole stored file.
	if _, err := io.Copy(io.Discard, hr); err != nil {
		if ctx.Err() != nil {
			return fail("cancelled")
		}
		return fail("download broke off after %s: %v", HumanBytes(hr.n), err)
	}
	v.Bytes = hr.n
	sum := hex.EncodeToString(h.Sum(nil))
	switch {
	case hr.n != size:
		return fail("S3 says the file is %s but %s were read", HumanBytes(size), HumanBytes(hr.n))
	case merr != nil:
		gaps = append(gaps, "no manifest, so the checksum couldn't be compared")
	case m.Size != 0 && m.Size != hr.n:
		return fail("the file is %s but was %s when it was uploaded: it's truncated or was replaced", HumanBytes(hr.n), HumanBytes(m.Size))
	case m.SHA256 != "" && m.SHA256 != sum:
		return fail("the file's SHA-256 doesn't match the one recorded at upload: it was changed or corrupted in the bucket")
	default:
		notes = append([]string{"checksum matches"}, notes...)
	}
	v.Status = VerifyOK
	if len(gaps) > 0 {
		v.Status = VerifyPartial
	}
	v.Detail = strings.Join(append(notes, gaps...), "; ")
	v.Duration = time.Since(start).Seconds()
	return v
}

// decompressor returns a reader for the archive inside format's compression.
// A nil reader means the format can't be decompressed here (what says why).
func decompressor(r io.Reader, format string) (io.Reader, string, error) {
	switch {
	case strings.HasSuffix(format, ".zst"):
		zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, "", fmt.Errorf("zstd: %v", err)
		}
		return zstdCloser{zr}, "zstd decompresses", nil
	case strings.HasSuffix(format, ".gz"):
		gr, err := gzip.NewReader(r)
		if err != nil {
			return nil, "", fmt.Errorf("it isn't valid gzip: %v", err)
		}
		return gr, "gzip decompresses", nil
	case strings.HasSuffix(format, ".lzo"):
		return nil, "lzo archives can't be unpacked by Pylon", nil
	}
	return r, "", nil
}

type zstdCloser struct{ *zstd.Decoder }

func (z zstdCloser) Close() error { z.Decoder.Close(); return nil }

// checkStructure reads the archive through and describes it.
func checkStructure(r io.Reader, typ string) (string, error) {
	if typ == "lxc" {
		return checkTar(r)
	}
	return checkVMA(r)
}

func checkTar(r io.Reader) (string, error) {
	tr := tar.NewReader(r)
	var files int
	var bytes int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the container archive is damaged after %d entries: %v", files, err)
		}
		if h.Typeflag == tar.TypeReg {
			files++
			bytes += h.Size
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return "", fmt.Errorf("the container archive is cut short in %s: %v", h.Name, err)
		}
	}
	if files == 0 {
		return "", errors.New("the container archive has no files in it")
	}
	return fmt.Sprintf("tar reads through: %d files, %s", files, HumanBytes(bytes)), nil
}

// VMA layout (big-endian), from Proxmox's vma.h: a header starting "VMA\0",
// version 1, a 16-byte UUID and, at offset 56, the header's full size. Then
// extents to the end: a 512-byte header starting "VMAE" with the number of
// 4 KiB blocks that follow at offset 6 and the archive's UUID at offset 8.
const (
	vmaHeaderMin     = 60
	vmaExtentHeader  = 512
	vmaBlockSize     = 4096
	vmaMaxExtentBlks = 59 * 16
)

func checkVMA(r io.Reader) (string, error) {
	h := make([]byte, vmaHeaderMin)
	if _, err := io.ReadFull(r, h); err != nil {
		return "", fmt.Errorf("the VM archive is too short to be a VMA file: %v", err)
	}
	if !bytes.Equal(h[0:4], []byte("VMA\x00")) {
		return "", errors.New("the VM archive doesn't start like a VMA file")
	}
	if v := binary.BigEndian.Uint32(h[4:8]); v != 1 {
		return "", fmt.Errorf("the VM archive is VMA version %d, expected 1", v)
	}
	uuid := append([]byte(nil), h[8:24]...)
	hsize := int64(binary.BigEndian.Uint32(h[56:60]))
	if hsize < vmaHeaderMin || hsize > 64<<20 {
		return "", fmt.Errorf("the VM archive's header size (%d) isn't plausible", hsize)
	}
	if _, err := io.CopyN(io.Discard, r, hsize-vmaHeaderMin); err != nil {
		return "", fmt.Errorf("the VM archive is cut short in its header: %v", err)
	}
	eh := make([]byte, vmaExtentHeader)
	var extents int
	var data int64
	for {
		n, err := io.ReadFull(r, eh)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the VM archive is cut short after %d extents (%d bytes of the next header)", extents, n)
		}
		if !bytes.Equal(eh[0:4], []byte("VMAE")) {
			return "", fmt.Errorf("the VM archive is damaged: extent %d doesn't start like one", extents+1)
		}
		if !bytes.Equal(eh[8:24], uuid) {
			return "", fmt.Errorf("the VM archive is damaged: extent %d belongs to another archive", extents+1)
		}
		blocks := int64(binary.BigEndian.Uint16(eh[6:8]))
		if blocks > vmaMaxExtentBlks {
			return "", fmt.Errorf("the VM archive is damaged: extent %d claims %d blocks", extents+1, blocks)
		}
		if _, err := io.CopyN(io.Discard, r, blocks*vmaBlockSize); err != nil {
			return "", fmt.Errorf("the VM archive is cut short in extent %d: %v", extents+1, err)
		}
		extents++
		data += blocks * vmaBlockSize
	}
	return fmt.Sprintf("VMA reads through: %d extents, %s of disk data", extents, HumanBytes(data)), nil
}

// ---- remembered results ----

// verifications keeps each archive's latest check, per target, in
// verifications.json, so the UI can show it next to the backup.
type verifications struct {
	path string
	mu   sync.Mutex
	m    map[string]map[string]Verification // target id → key → result
}

func openVerifications(dataDir string) *verifications {
	v := &verifications{path: filepath.Join(dataDir, "verifications.json"), m: map[string]map[string]Verification{}}
	if b, err := os.ReadFile(v.path); err == nil {
		_ = json.Unmarshal(b, &v.m)
	}
	return v
}

func (v *verifications) put(target string, r Verification) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.m[target] == nil {
		v.m[target] = map[string]Verification{}
	}
	v.m[target][r.Key] = r
	// Keep the file small: at most 5,000 results per target, newest kept.
	if len(v.m[target]) > 5000 {
		list := make([]Verification, 0, len(v.m[target]))
		for _, x := range v.m[target] {
			list = append(list, x)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Checked.After(list[j].Checked) })
		for _, x := range list[5000:] {
			delete(v.m[target], x.Key)
		}
	}
	b, _ := json.Marshal(v.m)
	tmp := v.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, v.path)
	}
}

func (v *verifications) forTarget(target string) map[string]Verification {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := map[string]Verification{}
	for k, x := range v.m[target] {
		out[k] = x
	}
	return out
}

// Verified returns the latest check of each archive in a target.
func (r *Runner) Verified(targetID string) map[string]Verification {
	return r.verified.forTarget(targetID)
}

type logOnly struct{ run *Run }

func (e logOnly) Logf(format string, a ...any) { e.run.logf(format, a...) }
func (e logOnly) AddBytes(int64)               {}

// ---- runs ----

// StartVerify checks archives in a target as a run of kind "verify".
func (r *Runner) StartVerify(targetID string, keys []string, k VerifyKey, trigger, user string) (string, error) {
	target, ok := r.Cfg.Get().Target(targetID)
	if !ok {
		return "", errors.New("target not found")
	}
	if len(keys) == 0 {
		return "", errors.New("choose at least one backup to check")
	}
	store, err := s3store.New(target)
	if err != nil {
		return "", err
	}
	name := "Check 1 backup"
	if len(keys) > 1 {
		name = fmt.Sprintf("Check %d backups", len(keys))
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &Run{ID: config.NewID(8), Kind: "verify", JobName: name, TargetID: target.ID, Trigger: trigger, User: user,
		Started: time.Now(), Status: "running", cancel: cancel}
	for _, key := range keys {
		b, _ := s3store.ParseKey(key)
		run.Guests = append(run.Guests, &GuestResult{VMID: b.VMID, Type: b.Type, Node: b.Node, Key: key, Status: "queued"})
	}
	r.add(run)
	go func() {
		defer cancel()
		defer r.finish(run)
		run.logf("Checking %d backup(s) in s3://%s/%s", len(keys), target.Bucket, strings.Trim(target.Prefix, "/"))
		for _, gr := range run.Guests {
			if ctx.Err() != nil {
				run.update(func() { gr.Status, gr.Error = "skipped", "cancelled" })
				continue
			}
			r.verifyGuest(ctx, run, gr, target.ID, store, k, false)
			r.save()
		}
	}()
	return run.ID, nil
}

// verifyGuest checks gr.Key and records the result on the guest and in
// verifications.json. A failed check makes the guest an error. afterBackup:
// the guest's row already shows the backup's size and time, so keep them.
func (r *Runner) verifyGuest(ctx context.Context, run *Run, gr *GuestResult, targetID string, store *s3store.Store, k VerifyKey, afterBackup bool) Verification {
	var ev Events = runEvents{run, gr}
	if afterBackup {
		ev = logOnly{run}
	} else {
		run.update(func() { gr.Status = "running" })
	}
	run.logf("▶ checking %s", gr.Key)
	res := VerifyArchive(ctx, store, gr.Key, k, ev)
	if ctx.Err() == nil {
		r.verified.put(targetID, res)
	}
	run.update(func() {
		gr.Check = res.Status
		if !afterBackup {
			gr.Bytes, gr.Duration = res.Bytes, res.Duration
		}
		switch res.Status {
		case VerifyFailed:
			gr.Status, gr.Error = "error", "check failed: "+res.Error
			if afterBackup {
				gr.Error = "uploaded, but the check after upload failed: " + res.Error
			}
		default:
			gr.Status, gr.Note = "ok", res.Detail
		}
	})
	switch res.Status {
	case VerifyOK:
		run.logf("✓ %s: %s", gr.Key, res.Detail)
	case VerifyPartial:
		run.logf("✓ %s (partly checked): %s", gr.Key, res.Detail)
	default:
		run.logf("✗ %s: %s", gr.Key, res.Error)
	}
	return res
}
