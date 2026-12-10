package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Secrets in config.json (S3 secret keys, the PVE API token, encryption
// passphrases, the session secret) are stored encrypted with AES-256-GCM
// under a random key kept in secret.key (0600) next to it, so a copy of
// config.json alone (a backup, a support bundle, a pasted file) gives nothing
// away. In memory they are plain. Each value is bound to its field, so one
// can't be moved to another. Plain values from older versions are encrypted
// the next time the config is saved, which Open does at once.

const sealPrefix = "enc:v1:"

// KeyFile is the name of the key file in the data directory.
const KeyFile = "secret.key"

func loadOrCreateKey(dir string) ([]byte, error) {
	p := filepath.Join(dir, KeyFile)
	b, err := os.ReadFile(p)
	if err == nil {
		k, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(k) != 32 {
			return nil, fmt.Errorf("%s is damaged: it should hold 64 hex characters", p)
		}
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return nil, err
	}
	// O_EXCL: two processes starting at once must not each write a key.
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return loadOrCreateKey(dir)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.WriteString(hex.EncodeToString(k) + "\n"); err != nil {
		return nil, err
	}
	return k, f.Sync()
}

func seal(key []byte, field, plain string) (string, error) {
	if plain == "" || strings.HasPrefix(plain, sealPrefix) {
		return plain, nil
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := gcm.Seal(nonce, nonce, []byte(plain), []byte(field))
	return sealPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

func unseal(key []byte, field, v string) (string, error) {
	if !strings.HasPrefix(v, sealPrefix) {
		return v, nil // plain, from before encryption: sealed on the next save
	}
	if key == nil {
		return "", fmt.Errorf("%s is encrypted but there's no %s", field, KeyFile)
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(v, sealPrefix))
	if err != nil {
		return "", fmt.Errorf("%s: %w", field, err)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("%s: too short", field)
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(field))
	if err != nil {
		return "", fmt.Errorf("%s can't be decrypted with %s (a different key file?)", field, KeyFile)
	}
	return string(plain), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// secretFields visits every secret in c with a stable name for it.
func secretFields(c *Config, fn func(field string, v *string) error) error {
	if err := fn("sessionSecret", &c.SessionSecret); err != nil {
		return err
	}
	if err := fn("pve.apiToken", &c.PVE.APIToken); err != nil {
		return err
	}
	for i := range c.Targets {
		if err := fn("target."+c.Targets[i].ID+".secretKey", &c.Targets[i].SecretKey); err != nil {
			return err
		}
	}
	for i := range c.Jobs {
		if err := fn("job."+c.Jobs[i].ID+".encryptPassphrase", &c.Jobs[i].EncryptPassphrase); err != nil {
			return err
		}
	}
	if err := fn("email.password", &c.Email.Password); err != nil {
		return err
	}
	if err := fn("alerts.ntfyToken", &c.Alerts.NtfyToken); err != nil {
		return err
	}
	if err := fn("knowledgeBank.key", &c.KnowledgeBank.Key); err != nil {
		return err
	}
	return fn("hostBackup.encryptPassphrase", &c.HostBackup.EncryptPassphrase)
}
