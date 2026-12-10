package db

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
)

// slugPattern matches DNS-label-safe identifiers (aligned with FrameFlow peers.yaml):
// lowercase alphanumeric with optional internal hyphens, 1..63 chars.
var slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidateSlug verifies that a device or team slug is DNS-label safe.
func ValidateSlug(slug string) error {
	if !slugPattern.MatchString(slug) {
		return fmt.Errorf("%w: slug %q must be 1-63 lowercase letters/digits with internal hyphens", ErrInvalid, slug)
	}
	return nil
}

// GenerateIngestToken creates a 192-bit cryptographically random URL-safe bearer token
// along with its SHA-256 hex digest for storage.
func GenerateIngestToken() (plain string, hash string, err error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", fmt.Errorf("generate random token: %w", err)
	}
	plain = base64.RawURLEncoding.EncodeToString(raw[:])
	return plain, HashToken(plain), nil
}

// HashToken returns the lowercase SHA-256 hex digest of a plaintext ingest token.
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// VerifyTokenHash checks plaintext against a stored SHA-256 hex hash in constant time.
func VerifyTokenHash(plain, storedHash string) bool {
	if plain == "" || storedHash == "" {
		return false
	}
	candidate := HashToken(plain)
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(storedHash)) == 1
}
