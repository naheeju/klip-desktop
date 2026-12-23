package security

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// secretBytes of randomness make guessing hopeless, which is also why a plain
// SHA-256 (not a slow password hash) is enough to store device secrets.
const secretBytes = 32

// Secrets generates and checks device secrets.
type Secrets struct{}

// New returns a fresh URL-safe random secret.
func (Secrets) New() (string, error) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("security: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Hash returns the form of a secret that is safe to store.
func (Secrets) Hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Verify reports whether secret matches a stored hash, in constant time.
func (s Secrets) Verify(secret, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(s.Hash(secret)), []byte(hash)) == 1
}

// OneTimeToken is the short-lived token carried by the pairing QR code.
type OneTimeToken struct {
	value   string
	expires time.Time

	mu   sync.Mutex
	used bool
}

// NewOneTimeToken returns a token that is valid once, within ttl.
func NewOneTimeToken(ttl time.Duration) (*OneTimeToken, error) {
	v, err := Secrets{}.New()
	if err != nil {
		return nil, err
	}
	return &OneTimeToken{value: v, expires: time.Now().Add(ttl)}, nil
}

// Value is what goes into the QR code.
func (t *OneTimeToken) Value() string { return t.value }

// Consume reports whether candidate is the token, and burns it if so.
func (t *OneTimeToken) Consume(candidate string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.used || time.Now().After(t.expires) ||
		subtle.ConstantTimeCompare([]byte(candidate), []byte(t.value)) != 1 {
		return false
	}
	t.used = true
	return true
}

// Used reports whether a device has already presented the token.
func (t *OneTimeToken) Used() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.used
}
