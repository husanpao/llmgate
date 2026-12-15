package exchange

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/pbkdf2"
)

// Parameters of the export file format (lg_config_io).
const (
	// Format and Version identify a LiteGate configuration file.
	Format  = "litegate-config"
	Version = 1
	// MinPassphrase is the shortest passphrase export accepts.
	MinPassphrase = 8

	iter   = 200000
	aad    = "litegate-export"
	check  = "litegate-config-check"
	keyLen = 32
)

// derive implements crypto:pbkdf2_hmac(sha256, Pass, Salt, Iter, 32).
func derive(passphrase string, salt []byte, iterations int) []byte {
	return pbkdf2.Key([]byte(passphrase), salt, iterations, keyLen, sha256.New)
}

// seal produces base64(IV | Tag | Ciphertext) with AES-256-GCM and the export
// AAD, the exact layout lg_config_io:seal/2 writes.
func seal(key []byte, plain string) (string, error) {
	block, err := aes.NewCipher(key)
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
	sealed := gcm.Seal(nil, iv, []byte(plain), []byte(aad))
	body := sealed[:len(sealed)-gcm.Overhead()]
	tag := sealed[len(sealed)-gcm.Overhead():]
	raw := make([]byte, 0, len(iv)+len(tag)+len(body))
	raw = append(raw, iv...)
	raw = append(raw, tag...)
	raw = append(raw, body...)
	return base64.StdEncoding.EncodeToString(raw), nil
}

// open reverses seal. It reports false for anything that is not a valid sealed
// value under this key, like lg_config_io:open/2.
func open(key []byte, sealed string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", false
	}
	if len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", false
	}
	iv := raw[:gcm.NonceSize()]
	tag := raw[gcm.NonceSize() : gcm.NonceSize()+gcm.Overhead()]
	body := raw[gcm.NonceSize()+gcm.Overhead():]
	combined := make([]byte, 0, len(body)+len(tag))
	combined = append(combined, body...)
	combined = append(combined, tag...)
	plain, err := gcm.Open(nil, iv, combined, []byte(aad))
	if err != nil {
		return "", false
	}
	return string(plain), true
}

// randomBytes returns n cryptographically random bytes.
func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// decodeSalt parses the base64 salt of the kdf block.
func decodeSalt(v string) ([]byte, bool) {
	salt, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	if err != nil || len(salt) == 0 {
		return nil, false
	}
	return salt, true
}

var errDecrypt = errors.New("decrypt_failed")
