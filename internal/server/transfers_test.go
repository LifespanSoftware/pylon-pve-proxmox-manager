package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/pylon-ve/pylon/internal/s3store"
)

func (e *testEnv) raw(method, path, cookie string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("X-Pylon", "1")
	r.Host = e.host
	r.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func TestUploadAndDownloadBackup(t *testing.T) {
	e, _ := newFilesEnv(t)
	c := e.login("root@pam")
	id, _ := age.GenerateX25519Identity()
	data := bytes.Repeat([]byte("vma archive bytes "), 50000)
	name := "vzdump-qemu-101-2026_11_20-02_30_00.vma.zst"

	prepare := func(body map[string]any) (string, string, *httptest.ResponseRecorder) {
		w := e.do("POST", "/api/targets/t/uploads", c, body)
		var out struct{ Token, Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Token, out.Key, w
	}

	// Upload, encrypting to a public key on the way.
	tok, key, w := prepare(map[string]any{"name": name, "size": len(data), "node": "pve1", "encryption": "key", "recipient": id.Recipient().String()})
	if w.Code != 200 || key != "pve1/qemu/101/"+name+".age" {
		t.Fatalf("prepare: %d %s", w.Code, w.Body)
	}
	if w := e.raw("PUT", "/api/transfers/"+tok, c, data); w.Code != 200 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	// The token was single-use.
	if w := e.raw("PUT", "/api/transfers/"+tok, c, data); w.Code != 404 {
		t.Fatalf("token reused: %d", w.Code)
	}
	st, _ := s3store.New(e.cfg.Get().Targets[0])
	m, err := st.GetManifest(context.Background(), key)
	if err != nil || m.Encryption != "age-x25519" || m.GuestName != "home-assistant" || !strings.Contains(m.Job, "uploaded") {
		t.Fatalf("manifest: %v %+v", err, m)
	}
	obj, _, _ := st.Open(context.Background(), key)
	stored, _ := io.ReadAll(obj)
	obj.Close()
	if bytes.Contains(stored, []byte("vma archive bytes")) {
		t.Fatal("stored unencrypted")
	}

	// The same name again is refused; so are names that aren't vzdump's.
	if _, _, w := prepare(map[string]any{"name": name, "size": 10, "encryption": "key", "recipient": id.Recipient().String()}); w.Code != 400 {
		t.Fatalf("duplicate accepted: %d", w.Code)
	}
	if _, _, w := prepare(map[string]any{"name": "my-vm.img", "size": 10}); w.Code != 400 || !strings.Contains(w.Body.String(), "vzdump") {
		t.Fatalf("bad name: %d %s", w.Code, w.Body)
	}

	// A cut-short upload leaves nothing behind.
	short := "vzdump-lxc-103-2026_11_21-02_30_00.tar.zst"
	tok, key2, _ := prepare(map[string]any{"name": short, "size": 1000})
	if w := e.raw("PUT", "/api/transfers/"+tok, c, make([]byte, 400)); w.Code != 400 {
		t.Fatalf("short upload: %d %s", w.Code, w.Body)
	}
	if ok, _ := st.Exists(context.Background(), key2); ok {
		t.Fatal("half an archive left in the bucket")
	}

	// Download: a wrong key fails before anything streams.
	other, _ := age.GenerateX25519Identity()
	if w := e.do("POST", "/api/targets/t/backups/download", c, map[string]any{"key": key, "decrypt": true, "identity": other.String()}); w.Code != 400 {
		t.Fatalf("wrong key: %d %s", w.Code, w.Body)
	}
	// Decrypted with the right one, it's the original file.
	w = e.do("POST", "/api/targets/t/backups/download", c, map[string]any{"key": key, "decrypt": true, "identity": id.String()})
	var dl struct{ URL string }
	_ = json.Unmarshal(w.Body.Bytes(), &dl)
	if w.Code != 200 || !strings.HasPrefix(dl.URL, "/api/transfers/") {
		t.Fatalf("prepare download: %d %s", w.Code, w.Body)
	}
	got := e.raw("GET", dl.URL, c, nil)
	if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), data) || !strings.Contains(got.Header().Get("Content-Disposition"), name+`"`) {
		t.Fatalf("download: %d, %d bytes, %q", got.Code, got.Body.Len(), got.Header().Get("Content-Disposition"))
	}
	if again := e.raw("GET", dl.URL, c, nil); again.Code != 404 {
		t.Fatalf("download link reused: %d", again.Code)
	}
	// As stored: the encrypted bytes, with the .age name.
	w = e.do("POST", "/api/targets/t/backups/download", c, map[string]any{"key": key})
	_ = json.Unmarshal(w.Body.Bytes(), &dl)
	got = e.raw("GET", dl.URL, c, nil)
	if !bytes.Equal(got.Body.Bytes(), stored) || !strings.Contains(got.Header().Get("Content-Disposition"), ".age\"") {
		t.Fatalf("as stored: %d bytes", got.Body.Len())
	}

	// An already-encrypted .age file is stored as it is.
	tok, key3, w := prepare(map[string]any{"name": "vzdump-qemu-102-2026_11_22-02_30_00.vma.zst.age", "size": len(stored), "encryption": "key", "recipient": id.Recipient().String()})
	if w.Code != 200 || strings.HasSuffix(key3, ".age.age") {
		t.Fatalf("age upload: %d %s %s", w.Code, w.Body, key3)
	}
	if w := e.raw("PUT", "/api/transfers/"+tok, c, stored); w.Code != 200 {
		t.Fatalf("age upload: %d %s", w.Code, w.Body)
	}
	list, _ := st.List(context.Background(), "")
	if len(list) != 2 {
		t.Fatalf("restore list: %+v", list)
	}
}
