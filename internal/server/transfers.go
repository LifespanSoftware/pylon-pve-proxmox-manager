package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/backup"
	"github.com/pylon-ve/pylon/internal/config"
	"github.com/pylon-ve/pylon/internal/s3store"
)

// Backup downloads to and uploads from the browser. Both are two steps: a
// JSON request checks everything (and carries any key, so it never ends up
// in a URL or a proxy log) and returns a single-use token; the transfer
// itself then streams through Pylon without touching its disk.

type transfer struct {
	user     string
	target   config.Target
	key      string // relative object key
	expires  time.Time
	identity age.Identity  // download: decrypt with this (nil: as stored)
	rc       age.Recipient // upload: encrypt with this (nil: as is)
	encName  string
	size     int64 // upload: declared size
	guest    string
	node     string
	note     string
}

type transferStore struct {
	mu sync.Mutex
	m  map[string]*transfer
}

func (ts *transferStore) put(t *transfer) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.m == nil {
		ts.m = map[string]*transfer{}
	}
	now := time.Now()
	for k, x := range ts.m {
		if now.After(x.expires) {
			delete(ts.m, k)
		}
	}
	tok := config.NewID(24)
	ts.m[tok] = t
	return tok
}

// take returns the transfer for tok once, if it belongs to user and hasn't
// expired.
func (ts *transferStore) take(tok, user string) (*transfer, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.m[tok]
	if !ok || t.user != user || time.Now().After(t.expires) {
		return nil, false
	}
	delete(ts.m, tok)
	return t, true
}

// ---- download ----

// prepareDownload serves POST /api/targets/{id}/backups/download
// {key, decrypt, identity, passphrase}: it checks the backup exists and,
// when decrypting, that the key opens it, then returns a one-time URL.
func (s *Server) prepareDownload(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Key        string `json:"key"`
		Decrypt    bool   `json:"decrypt"`
		Identity   string `json:"identity"`
		Passphrase string `json:"passphrase"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tid := r.PathValue("id")
	t, ok := s.Cfg.Get().Target(tid)
	b, isBackup := s3store.ParseKey(in.Key)
	var err error
	switch {
	case !ok:
		err = errors.New("target not found")
	case !isBackup:
		err = errors.New("not a backup archive")
	case in.Decrypt && !b.Encrypted:
		in.Decrypt = false
	}
	x := &transfer{user: ss.User, target: t, key: in.Key, expires: time.Now().Add(2 * time.Minute)}
	if err == nil {
		var st *s3store.Store
		st, err = s3store.New(t)
		if err == nil {
			var obj io.ReadCloser
			obj, _, err = st.Open(r.Context(), in.Key)
			if err == nil {
				if in.Decrypt {
					// Check the key now, on the header, not after gigabytes.
					x.identity, err = backup.Identity(in.Identity, in.Passphrase)
					if err == nil {
						if _, derr := age.Decrypt(obj, x.identity); derr != nil {
							err = errors.New("this key doesn't open the backup (wrong key or passphrase?)")
						}
					}
				}
				obj.Close()
			}
		}
	}
	detail := "as stored"
	if in.Decrypt {
		detail = "decrypted"
	}
	s.audit(r, ss.User, "backup.download", in.Key, joinNonEmpty(detail, "from target "+s.targetName(tid)), err)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": "/api/transfers/" + s.transfers.put(x)})
}

// download serves GET /api/transfers/{token}: the backup as a file.
func (s *Server) download(w http.ResponseWriter, r *http.Request, ss *session) {
	x, ok := s.transfers.take(r.PathValue("token"), ss.User)
	if !ok || x.size != 0 || x.rc != nil {
		writeErr(w, http.StatusNotFound, errors.New("this download link has expired or was already used; start the download again"))
		return
	}
	st, err := s3store.New(x.target)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	obj, size, err := st.Open(r.Context(), x.key)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	defer obj.Close()
	name := path.Base(x.key)
	var src io.Reader = obj
	if x.identity != nil {
		if src, err = age.Decrypt(obj, x.identity); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		name = strings.TrimSuffix(name, ".age")
	} else {
		w.Header().Set("Content-Length", fmt.Sprint(size))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, src)
}

// ---- upload ----

// prepareUpload serves POST /api/targets/{id}/uploads: a vzdump archive from
// the person's computer. The file name must be vzdump's own
// (vzdump-qemu-101-2026_11_27-02_30_00.vma.zst); an .age file is stored as
// it is, anything else is encrypted as chosen.
func (s *Server) prepareUpload(w http.ResponseWriter, r *http.Request, ss *session) {
	var in struct {
		Name       string `json:"name"`
		Size       int64  `json:"size"`
		Node       string `json:"node"`
		Encryption string `json:"encryption"` // none | job | key | passphrase
		JobID      string `json:"jobId"`
		Recipient  string `json:"recipient"`
		Passphrase string `json:"passphrase"`
		Note       string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tid := r.PathValue("id")
	cfg := s.Cfg.Get()
	t, ok := cfg.Target(tid)
	if in.Node == "" {
		in.Node = cfg.PVE.Node
	}
	key, b, err := uploadKey(in.Name, in.Node)
	switch {
	case !ok:
		err = errors.New("target not found")
	case err != nil:
	case in.Size <= 0:
		err = errors.New("the file is empty")
	case strings.ContainsAny(in.Node, "/\\ ") || in.Node == "":
		err = errors.New("invalid node name")
	}
	x := &transfer{user: ss.User, target: t, size: in.Size, node: in.Node, note: strings.TrimSpace(in.Note), expires: time.Now().Add(10 * time.Minute)}
	if err == nil && !b.Encrypted {
		job := config.Job{}
		switch in.Encryption {
		case "", "none":
		case "job":
			j, ok := cfg.Job(in.JobID)
			if !ok {
				err = errors.New("job not found")
			}
			job = config.Job{EncryptRecipient: j.EncryptRecipient, EncryptPassphrase: j.EncryptPassphrase}
		case "key":
			job.EncryptRecipient = strings.TrimSpace(in.Recipient)
		case "passphrase":
			job.EncryptPassphrase = in.Passphrase
		default:
			err = fmt.Errorf("unknown encryption %q", in.Encryption)
		}
		if err == nil {
			x.rc, x.encName, err = backup.Recipient(job)
			if err == nil && in.Encryption != "" && in.Encryption != "none" && x.rc == nil {
				err = errors.New("that choice has no key: give a public key or passphrase, or upload unencrypted")
			}
		}
		if x.rc != nil {
			key += ".age"
		}
	}
	if b.Encrypted {
		x.encName = "age"
	}
	x.key = key
	if err == nil {
		var st *s3store.Store
		if st, err = s3store.New(t); err == nil {
			var exists bool
			if exists, err = st.Exists(r.Context(), key); err == nil && exists {
				err = fmt.Errorf("%s is already in this target", key)
			}
		}
	}
	if err == nil {
		x.guest = s.guestName(r, ss, b.VMID, b.Type)
	}
	if err != nil {
		s.audit(r, ss.User, "backup.upload", in.Name, "to target "+s.targetName(tid), err)
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": s.transfers.put(x), "key": key})
}

// uploadKey is where an uploaded archive goes: <node>/<type>/<vmid>/<name>.
func uploadKey(name, node string) (string, s3store.Backup, error) {
	name = path.Base(strings.TrimSpace(name))
	key := path.Join(node, "x", "0", name)
	b, ok := s3store.ParseKey(key)
	if !ok {
		return "", b, fmt.Errorf("%q isn't a vzdump archive name. Pylon needs vzdump's own name, like vzdump-qemu-101-2026_11_27-02_30_00.vma.zst (or vzdump-lxc-…tar.zst), to know which guest and time it is", name)
	}
	for _, bad := range []string{".log", ".notes", ".manifest.json"} {
		if strings.HasSuffix(name, bad) {
			return "", b, errors.New("upload the archive itself, not its " + bad + " file")
		}
	}
	return s3store.ArchiveKey(node, b.Type, b.VMID, b.Time, b.Format, b.Encrypted), b, nil
}

func (s *Server) guestName(r *http.Request, ss *session, vmid int, typ string) string {
	res, err := s.PVE.Resources(r.Context(), s.sessionAuth(ss), "vm")
	if err != nil {
		return ""
	}
	for _, g := range res {
		if g.VMID == vmid && g.Type == typ {
			return g.Name
		}
	}
	return ""
}

// upload serves PUT /api/transfers/{token}: the file itself as the body,
// streamed (and encrypted if chosen) into S3, then the manifest.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, ss *session) {
	x, ok := s.transfers.take(r.PathValue("token"), ss.User)
	if !ok || x.size == 0 {
		writeErr(w, http.StatusNotFound, errors.New("this upload has expired or was already used; start it again"))
		return
	}
	st, err := s3store.New(x.target)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	start := time.Now()
	ctx := r.Context()
	// The body must be exactly the size announced: more is refused, less
	// means the browser stopped (cancel, lost connection).
	body := &countReader{r: io.LimitReader(r.Body, x.size+1)}
	var src io.Reader = body
	encDone := make(chan error, 1)
	var pr *io.PipeReader
	if x.rc != nil {
		var pw *io.PipeWriter
		pr, pw = io.Pipe()
		go func() {
			enc, err := age.Encrypt(pw, x.rc)
			if err == nil {
				_, err = io.Copy(enc, body)
				if err == nil {
					err = enc.Close()
				}
			}
			pw.CloseWithError(err)
			encDone <- err
		}()
		src = pr
	} else {
		encDone <- nil
	}
	h := sha256.New()
	size, err := st.Upload(ctx, x.key, io.TeeReader(src, h))
	if err != nil && pr != nil {
		_ = pr.CloseWithError(err) // unblock the encrypting side
	}
	if eerr := <-encDone; err == nil && eerr != nil {
		err = eerr
	}
	if err == nil && body.n != x.size {
		err = fmt.Errorf("received %s of %s; the upload was cut short", backup.HumanBytes(body.n), backup.HumanBytes(x.size))
	}
	if err != nil {
		_ = st.Delete(ctx, x.key) // never leave half an archive behind
		s.audit(r, ss.User, "backup.upload", x.key, "to target "+strconvQuote(x.target.Name), err)
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	m := s3store.Manifest{Key: x.key, SHA256: hex.EncodeToString(h.Sum(nil)), Size: size, GuestName: x.guest,
		Notes: x.note, Job: "uploaded by " + ss.User, Node: x.node, Encryption: x.encName, Created: start.UTC(),
		Duration: time.Since(start).Seconds(), Pylon: backup.Version}
	if x.encName == "age" {
		m.Encryption = "" // encrypted before upload, with a key Pylon doesn't know
		m.Notes = strings.TrimSpace("uploaded already encrypted (age). " + x.note)
	}
	_ = st.PutManifest(ctx, m)
	detail := "unencrypted"
	if x.encName != "" {
		detail = "encrypted (" + x.encName + ")"
	}
	s.audit(r, ss.User, "backup.upload", x.key, joinNonEmpty(backup.HumanBytes(size), detail, "to target "+strconvQuote(x.target.Name)), nil)
	writeJSON(w, http.StatusOK, map[string]any{"key": x.key, "size": size, "sha256": m.SHA256})
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func strconvQuote(s string) string { return `"` + s + `"` }
