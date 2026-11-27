package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Keyring holds the master key: AES-256-GCM sealing of secrets at rest and HMAC signing of
// tokens (signed URLs, public URL tokens).
type Keyring struct {
	aead    cipher.AEAD
	hmacKey []byte
	master  []byte
}

// LoadOrCreateMasterKey reads a 32-byte key (raw, hex or base64) from path, creating a
// random one (mode 0600) when the file does not exist.
func LoadOrCreateMasterKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
			return nil, err
		}
		return key, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseMasterKey(b)
}

func ParseMasterKey(b []byte) ([]byte, error) {
	if len(b) == 32 {
		return b, nil
	}
	s := strings.TrimSpace(string(b))
	if k, err := hex.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	if k, err := base64.StdEncoding.DecodeString(s); err == nil && len(k) == 32 {
		return k, nil
	}
	return nil, fmt.Errorf("master key must be 32 bytes (raw, hex or base64)")
}

func NewKeyring(master []byte) (*Keyring, error) {
	if len(master) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes")
	}
	blk, err := aes.NewCipher(master)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(append([]byte("ship-hmac:"), master...))
	return &Keyring{aead: aead, hmacKey: h[:], master: master}, nil
}

// Master returns the raw master key (to share with other packages' sealers).
func (k *Keyring) Master() []byte { return k.master }

// Seal encrypts plaintext and returns base64 text.
func (k *Keyring) Seal(plain []byte) (string, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := k.aead.Seal(nonce, nonce, plain, nil)
	return base64.StdEncoding.EncodeToString(out), nil
}

func (k *Keyring) Open(sealed string) ([]byte, error) {
	if sealed == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, err
	}
	n := k.aead.NonceSize()
	if len(b) < n {
		return nil, errors.New("sealed value too short")
	}
	return k.aead.Open(nil, b[:n], b[n:], nil)
}

// SealJSON seals v as JSON ("" for nil or empty values).
func (k *Keyring) SealJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" || string(b) == "{}" || string(b) == "[]" {
		return "", nil
	}
	return k.Seal(b)
}

func (k *Keyring) OpenJSON(sealed string, v any) error {
	b, err := k.Open(sealed)
	if err != nil || b == nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (k *Keyring) OpenString(sealed string) string {
	b, _ := k.Open(sealed)
	return string(b)
}

// MAC returns a base64url HMAC-SHA256 of parts joined by "|".
func (k *Keyring) MAC(parts ...string) string {
	m := hmac.New(sha256.New, k.hmacKey)
	m.Write([]byte(strings.Join(parts, "|")))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// CheckMAC compares in constant time.
func (k *Keyring) CheckMAC(mac string, parts ...string) bool {
	return hmac.Equal([]byte(mac), []byte(k.MAC(parts...)))
}

// HashSecret is the at-rest form of API keys, session tokens and share codes.
func HashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
