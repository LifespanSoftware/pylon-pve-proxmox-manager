package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretsEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Update(func(c *Config) error {
		c.PVE.APIToken = "root@pam!pylon=token-secret"
		c.Targets = []Target{{ID: "t1", Name: "R2", SecretKey: "s3-secret-key"}}
		c.Jobs = []Job{{ID: "j1", Name: "Nightly", EncryptPassphrase: "job pass"}}
		c.HostBackup.EncryptPassphrase = "host pass"
		return nil
	})
	b, _ := os.ReadFile(path)
	for _, plain := range []string{"token-secret", "s3-secret-key", "job pass", "host pass", s.Get().SessionSecret} {
		if strings.Contains(string(b), plain) {
			t.Errorf("%q is in config.json in plain text", plain)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, KeyFile)); st == nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file missing or not 0600: %v", st)
	}

	// Reopened, everything reads back.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c := s2.Get()
	if c.PVE.APIToken != "root@pam!pylon=token-secret" || c.Targets[0].SecretKey != "s3-secret-key" ||
		c.Jobs[0].EncryptPassphrase != "job pass" || c.HostBackup.EncryptPassphrase != "host pass" {
		t.Fatalf("secrets didn't round-trip: %+v", c)
	}
}

func TestPlainSecretsAreMigrated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	old := `{"pve":{"apiToken":"root@pam!x=old-plain"},"targets":[{"id":"a","secretKey":"plain-s3"}],"sessionSecret":"plain-session"}`
	_ = os.WriteFile(path, []byte(old), 0o600)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Get().PVE.APIToken != "root@pam!x=old-plain" || s.Get().SessionSecret != "plain-session" {
		t.Fatal("plain values weren't read")
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "old-plain") || strings.Contains(string(b), "plain-s3") {
		t.Fatal("plain secrets weren't encrypted on open")
	}
}

func TestSecretsNeedTheirKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	s, _ := Open(path)
	_ = s.Update(func(c *Config) error { c.PVE.APIToken = "tok"; return nil })

	// Values are bound to their field: moving one elsewhere doesn't decrypt.
	var raw map[string]any
	b, _ := os.ReadFile(path)
	_ = json.Unmarshal(b, &raw)
	raw["sessionSecret"] = raw["pve"].(map[string]any)["apiToken"]
	b, _ = json.Marshal(raw)
	_ = os.WriteFile(path, b, 0o600)
	if _, err := Open(path); err == nil {
		t.Fatal("a value moved to another field was accepted")
	}

	// A different key file fails with a clear error, not garbage.
	_ = s.Update(func(c *Config) error { return nil }) // rewrite a good file
	_ = os.WriteFile(filepath.Join(dir, KeyFile), []byte(strings.Repeat("ab", 32)+"\n"), 0o600)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), KeyFile) {
		t.Fatalf("wrong key: %v", err)
	}
}
