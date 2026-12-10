package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// These run deploy/pylon-update.sh against a fake release server, a fake
// systemctl and a temp data dir, as a hub and as an agent.

const newVer = "v9.9.9"

func arch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

func fakeBinary(ver string) []byte {
	return []byte("#!/bin/sh\n[ \"$1\" = version ] && echo 'pylon " + ver + "'\n")
}

func releaseServer(t *testing.T) string {
	t.Helper()
	name := "pylon-" + newVer + "-linux-" + arch()
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	bin := fakeBinary(newVer)
	_ = tw.WriteHeader(&tar.Header{Name: name + "/pylon-linux-" + arch(), Mode: 0o755, Size: int64(len(bin))})
	_, _ = tw.Write(bin)
	_ = tw.Close()
	_ = gz.Close()
	sum := sha256.Sum256(tgz.Bytes())
	sums := hex.EncodeToString(sum[:]) + "  " + name + ".tar.gz\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			http.Redirect(w, r, "/tag/"+newVer, http.StatusFound)
		case "/tag/" + newVer:
			w.WriteHeader(200)
		case "/download/" + newVer + "/" + name + ".tar.gz":
			_, _ = w.Write(tgz.Bytes())
		case "/download/" + newVer + "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type scriptEnv struct {
	t    *testing.T
	dir  string
	data string
	bin  string
	env  []string
}

// newScriptEnv: restartMode is what the fake `systemctl restart pylon` does:
// "agent-up" rewrites the agent status file, "none" does nothing.
func newScriptEnv(t *testing.T, restartMode, healthURL string) *scriptEnv {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}
	dir := t.TempDir()
	e := &scriptEnv{t: t, dir: dir, data: filepath.Join(dir, "data"), bin: filepath.Join(dir, "pylon")}
	for _, d := range []string{e.data, filepath.Join(dir, "path"), filepath.Join(dir, "units"), filepath.Join(dir, "sbin")} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(e.bin, fakeBinary("v1.0.0"), 0o755)
	status := filepath.Join(e.data, "agent-status.json")
	systemctl := "#!/bin/sh\necho \"$*\" >> " + filepath.Join(dir, "systemctl.log") + "\n"
	if restartMode == "agent-up" {
		systemctl += "[ \"$1 $2\" = 'restart pylon' ] && printf '{\"startedUnix\":%s,\"heartbeatUnix\":%s,\"busy\":0}\\n' $(date +%s) $(date +%s) > " + status + "\n"
	}
	systemctl += "exit 0\n"
	_ = os.WriteFile(filepath.Join(dir, "path", "systemctl"), []byte(systemctl), 0o755)
	e.env = append(os.Environ(),
		"PATH="+filepath.Join(dir, "path")+":"+os.Getenv("PATH"),
		"PYLON_RELEASES_URL="+releaseServer(t), "PYLON_BIN="+e.bin, "PYLON_DATA="+e.data,
		"PYLON_SBIN="+filepath.Join(dir, "sbin"), "PYLON_UNIT_DIR="+filepath.Join(dir, "units"),
		"PYLON_HEALTH_URL="+healthURL, "PYLON_HEALTH_TRIES=2")
	return e
}

func (e *scriptEnv) run(args ...string) (string, error) {
	cmd := exec.Command("sh", append([]string{"../../deploy/pylon-update.sh"}, args...)...)
	cmd.Env = e.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *scriptEnv) version() string {
	out, _ := exec.Command(e.bin, "version").Output()
	return strings.TrimSpace(string(out))
}

func (e *scriptEnv) state() map[string]any {
	var m map[string]any
	b, err := os.ReadFile(filepath.Join(e.data, "update-state.json"))
	if err != nil || json.Unmarshal(b, &m) != nil {
		e.t.Fatalf("update-state.json: %s %v", b, err)
	}
	return m
}

func (e *scriptEnv) agent(busy int, beatAgo time.Duration) {
	_ = os.WriteFile(filepath.Join(e.data, "agent.json"), []byte(`{"node":"pve2"}`), 0o600)
	now := time.Now()
	_ = os.WriteFile(filepath.Join(e.data, "agent-status.json"),
		[]byte(fmt.Sprintf(`{"node":"pve2","startedUnix":%d,"heartbeatUnix":%d,"busy":%d}`+"\n", now.Add(-time.Hour).Unix(), now.Add(-beatAgo).Unix(), busy)), 0o644)
}

func TestUpdaterOnAgent(t *testing.T) {
	e := newScriptEnv(t, "agent-up", "http://127.0.0.1:1/") // a hub URL that never answers
	e.agent(0, 5*time.Second)
	if out, err := e.run(); err != nil || e.version() != "pylon "+newVer {
		t.Fatalf("idle agent: %v %s\n%s", err, e.version(), out)
	}
	if s := e.state(); s["result"] != "updated" || s["latest"] != newVer || s["current"] != "v1.0.0" {
		t.Errorf("state: %v", s)
	}
}

func TestUpdaterWaitsForBusyAgent(t *testing.T) {
	e := newScriptEnv(t, "agent-up", "")
	e.agent(1, 5*time.Second)
	if out, err := e.run(); err != nil || e.version() != "pylon v1.0.0" || !strings.Contains(out, "running") {
		t.Fatalf("busy agent should wait: %v %s\n%s", err, e.version(), out)
	}
	if s := e.state(); s["result"] != "busy" {
		t.Errorf("state: %v", s)
	}
	// A status file nobody has written for minutes is a dead agent, not a busy one.
	e.agent(1, 10*time.Minute)
	if out, err := e.run(); err != nil || e.version() != "pylon "+newVer {
		t.Fatalf("stale status: %v\n%s", err, out)
	}
}

func TestUpdaterRollsBackDeadAgent(t *testing.T) {
	e := newScriptEnv(t, "none", "")
	e.agent(0, 5*time.Second)
	out, err := e.run()
	if err == nil || e.version() != "pylon v1.0.0" {
		t.Fatalf("should roll back: %v %s\n%s", err, e.version(), out)
	}
	if b, _ := os.ReadFile(filepath.Join(e.data, "update-failed")); strings.TrimSpace(string(b)) != newVer {
		t.Errorf("update-failed: %q", b)
	}
	if s := e.state(); s["result"] != "rolled-back" || !strings.Contains(s["message"].(string), "status file") {
		t.Errorf("state: %v", s)
	}
	// Next run skips that release.
	if out, _ := e.run(); !strings.Contains(out, "skipping") || e.state()["result"] != "skipped" {
		t.Errorf("second run: %s %v", out, e.state())
	}
}

func TestUpdaterOnHub(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer health.Close()
	e := newScriptEnv(t, "none", health.URL+"/")
	if out, err := e.run("--check"); err != nil || e.state()["result"] != "available" || e.version() != "pylon v1.0.0" {
		t.Fatalf("check: %v %v\n%s", err, e.state(), out)
	}
	// A running backup in the hub's history makes it wait.
	_ = os.WriteFile(filepath.Join(e.data, "runs.json"), []byte(`[{"id":"x","status":"running"}]`), 0o600)
	if _, _ = e.run(); e.state()["result"] != "busy" {
		t.Fatalf("busy hub: %v", e.state())
	}
	_ = os.Remove(filepath.Join(e.data, "runs.json"))
	if out, err := e.run(); err != nil || e.version() != "pylon "+newVer || e.state()["result"] != "updated" {
		t.Fatalf("hub update: %v %v\n%s", err, e.state(), out)
	}
	if out, _ := e.run(); e.state()["result"] != "up-to-date" {
		t.Errorf("again: %v\n%s", e.state(), out)
	}
}

func TestUpdaterBacksUpDataFirst(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer health.Close()
	e := newScriptEnv(t, "none", health.URL+"/")
	_ = os.WriteFile(filepath.Join(e.data, "config.json"), []byte(`{"jobs":[]}`), 0o600)
	_ = os.WriteFile(filepath.Join(e.data, "secret.key"), []byte("key"), 0o600)
	_ = os.MkdirAll(filepath.Join(e.data, "dump"), 0o755)
	_ = os.WriteFile(filepath.Join(e.data, "dump", "big.vma"), []byte("not backed up"), 0o600)
	// Old backups beyond the newest five are removed.
	bdir := filepath.Join(e.data, "update-backups")
	_ = os.MkdirAll(bdir, 0o700)
	for i := 0; i < 6; i++ {
		f := filepath.Join(bdir, fmt.Sprintf("pylon-data-2026010%d-000000-v0.%d-to-v0.%d.tar.gz", i, i, i+1))
		_ = os.WriteFile(f, []byte("old"), 0o600)
		ts := time.Now().Add(-time.Duration(10-i) * time.Hour)
		_ = os.Chtimes(f, ts, ts)
	}
	if out, err := e.run(); err != nil || e.version() != "pylon "+newVer {
		t.Fatalf("update: %v\n%s", err, out)
	}
	list, _ := filepath.Glob(filepath.Join(bdir, "pylon-data-*.tar.gz"))
	if len(list) != 5 {
		t.Fatalf("kept %d backups: %v", len(list), list)
	}
	newest, _ := filepath.Glob(filepath.Join(bdir, "pylon-data-*-v1.0.0-to-"+newVer+".tar.gz"))
	if len(newest) != 1 {
		t.Fatalf("no backup of this update in %v", list)
	}
	names := tarNames(t, newest[0])
	if !names["config.json"] || !names["secret.key"] || names["dump/big.vma"] || names["update-state.json"] {
		t.Errorf("backup holds %v", names)
	}
	if st, _ := os.Stat(newest[0]); st.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v", st.Mode())
	}
}

func TestUpdaterRestoresDataOnRollback(t *testing.T) {
	e := newScriptEnv(t, "none", "")
	e.agent(0, 5*time.Second)
	_ = os.WriteFile(filepath.Join(e.data, "config.json"), []byte(`{"before":true}`), 0o600)
	// The fake systemctl lets the "new version" rewrite the config before it fails.
	sc := filepath.Join(e.dir, "path", "systemctl")
	b, _ := os.ReadFile(sc)
	_ = os.WriteFile(sc, []byte(strings.Replace(string(b), "exit 0\n",
		"[ \"$1 $2\" = 'restart pylon' ] && [ ! -f "+e.dir+"/once ] && touch "+e.dir+"/once && echo '{\"migrated\":true}' > "+filepath.Join(e.data, "config.json")+"\nexit 0\n", 1)), 0o755)
	if out, err := e.run(); err == nil {
		t.Fatalf("should roll back:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(e.data, "config.json")); string(b) != `{"before":true}` {
		t.Errorf("config after rollback: %s", b)
	}
}

func tarNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]bool{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		out[strings.TrimPrefix(h.Name, "./")] = true
	}
	return out
}
