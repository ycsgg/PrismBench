package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// CanonicalJSON marshals v to deterministic JSON. Go's encoding/json sorts map keys
// lexicographically, making it stable for structs and maps composed of JSON primitives.
func CanonicalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// SHA256Hex computes a lowercase hex SHA256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA256Canonical hashes the canonical JSON representation of v.
func SHA256Canonical(v any) (string, error) {
	b, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	return SHA256Hex(b), nil
}

// ShortHash returns the first n hex characters of a SHA256 digest of s.
func ShortHash(s string, n int) string {
	h := SHA256Hex([]byte(s))
	if n <= 0 || n >= len(h) {
		return h
	}
	return h[:n]
}
