// Package secret implements the cryptography used by the gateway:
//
//   - upstream API keys: AES-256-GCM, ciphertext "v1:" + base64(IV|Tag|Ct)
//   - gateway keys / login tokens: SHA-256 hex of a high-entropy random value
//   - console passwords: PBKDF2-HMAC-SHA256, "pbkdf2-sha256$Iter$Salt$Hash"
//   - value digests: HMAC-SHA256 with a purpose-derived subkey
//
// The master key comes from LITEGATE_ENCRYPTION_KEY (base64, 32 bytes) or from
// <data_dir>/secret.key, which is created on first use with mode 0600.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/pbkdf2"
)

const (
	// AAD is the additional authenticated data bound to every ciphertext.
	AAD = "litegate"
	// PBKDF2Iter is the console password iteration count.
	PBKDF2Iter = 210000
	// PasswordScheme is the prefix of stored password hashes.
	PasswordScheme = "pbkdf2-sha256"
)

// Keyring holds the master key and derived subkeys.
type Keyring struct {
	key []byte

	mu  sync.RWMutex
	sub map[string][]byte
}

// New builds a keyring from a 32-byte master key.
func New(key []byte) (*Keyring, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes, got %d", len(key))
	}
	return &Keyring{key: append([]byte(nil), key...), sub: map[string][]byte{}}, nil
}

// Load resolves the master key from the environment or <dataDir>/secret.key,
// generating the file when it does not exist yet. getenv is os.LookupEnv in
// production; warn receives human-readable notices.
func Load(getenv func(string) (string, bool), dataDir string, warn func(format string, args ...any)) (*Keyring, error) {
	if raw, ok := getenv("LITEGATE_ENCRYPTION_KEY"); ok && strings.TrimSpace(raw) != "" {
		key, err := decodeKey(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("LITEGATE_ENCRYPTION_KEY: %w", err)
		}
		return New(key)
	}

	path := filepath.Join(dataDir, "secret.key")
	data, err := os.ReadFile(path)
	if err == nil {
		key, decErr := decodeKey(strings.TrimSpace(string(data)))
		if decErr != nil {
			return nil, fmt.Errorf("master key %s: %w", path, decErr)
		}
		return New(key)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("master key %s: %w", path, err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)), 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	if warn != nil {
		warn("generated new master key at %s; back it up, or set LITEGATE_ENCRYPTION_KEY in production", path)
	}
	return New(key)
}

func decodeKey(b64 string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("bad base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("bad length: %d", len(key))
	}
	return key, nil
}

// Encrypt seals plaintext and returns "v1:" + base64(IV|Tag|Ciphertext).
func (k *Keyring) Encrypt(plaintext string) (string, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, iv, []byte(plaintext), []byte(AAD))
	out := make([]byte, 0, len(iv)+len(sealed))
	out = append(out, iv...)
	out = append(out, sealed...)
	return "v1:" + base64.StdEncoding.EncodeToString(out), nil
}

// Decrypt opens a value produced by Encrypt.
func (k *Keyring) Decrypt(ciphertext string) (string, error) {
	rest, ok := strings.CutPrefix(ciphertext, "v1:")
	if !ok {
		return "", errors.New("unsupported_format")
	}
	raw, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return "", errors.New("malformed")
	}
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("malformed")
	}
	iv, body := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, iv, body, []byte(AAD))
	if err != nil {
		return "", errors.New("decrypt_failed")
	}
	return string(plain), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RandomToken returns prefix + base64url(24 random bytes, no padding).
func RandomToken(prefix string) (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashPassword derives a PBKDF2-HMAC-SHA256 hash with a random 16-byte salt.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := pbkdf2.Key([]byte(password), salt, PBKDF2Iter, 32, sha256.New)
	return PasswordScheme + "$" + strconv.Itoa(PBKDF2Iter) + "$" +
		base64.StdEncoding.EncodeToString(salt) + "$" +
		base64.StdEncoding.EncodeToString(hash), nil
}

// VerifyPassword reports whether password matches the stored hash. It never
// returns early on malformed input.
func VerifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != PasswordScheme {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got := pbkdf2.Key([]byte(password), salt, iter, len(want), sha256.New)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// MAC returns HMAC-SHA256(subkey(purpose), data). Subkeys are cached.
func (k *Keyring) MAC(purpose string, data []byte) []byte {
	k.mu.RLock()
	sub, ok := k.sub[purpose]
	k.mu.RUnlock()
	if !ok {
		m := hmac.New(sha256.New, k.key)
		m.Write([]byte(purpose))
		sub = m.Sum(nil)
		k.mu.Lock()
		if k.sub == nil {
			k.sub = map[string][]byte{}
		}
		k.sub[purpose] = sub
		k.mu.Unlock()
	}
	m := hmac.New(sha256.New, sub)
	m.Write(data)
	return m.Sum(nil)
}
