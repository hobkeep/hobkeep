// Package apikey implements hobkeep's per-app API keys: the token format,
// the on-disk key store (hashes only) and verification.
//
// A token looks like hobkeep_<id>_<secret>. The id is 12 lowercase hex
// characters and is not secret: it names the key in logs, metrics and the
// CLI. The secret is 32 random bytes written as exactly 43 base62
// characters. Only SHA-256(secret) is stored. A fast hash is right here:
// the secret has 256 bits of entropy, so there is nothing for a slow KDF to
// protect against, and verification runs on every request.
//
// The fixed prefix exists so secret scanners (gitleaks, GitHub secret
// scanning) can recognise a leaked key; see .gitleaks.toml.
package apikey

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
)

// Prefix starts every token.
const Prefix = "hobkeep_"

const (
	idLen     = 12
	secretLen = 43 // ceil(256 / log2(62))
	// TokenLen is the exact length of a token.
	TokenLen = len(Prefix) + idLen + 1 + secretLen
)

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// ErrMalformed means the string is not a hobkeep token. Callers must not
// echo the rejected value anywhere: it may be a real secret for some other
// service that was pasted by mistake.
var ErrMalformed = errors.New("malformed API key")

// Token is a parsed key. Secret must never be logged.
type Token struct {
	ID     string
	Secret string
}

// String returns the full token.
func (t Token) String() string { return Prefix + t.ID + "_" + t.Secret }

// Hash returns the hex SHA-256 of the secret part, as stored.
func (t Token) Hash() string { return HashSecret(t.Secret) }

// HashSecret returns the stored form of a secret.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Generate returns a new random token.
func Generate() (Token, error) {
	var id [idLen / 2]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Token{}, err
	}
	var sec [32]byte
	if _, err := rand.Read(sec[:]); err != nil {
		return Token{}, err
	}
	return Token{ID: hex.EncodeToString(id[:]), Secret: encode62(sec[:])}, nil
}

// encode62 writes b as a fixed-width, zero-padded base62 number.
func encode62(b []byte) string {
	n := new(big.Int).SetBytes(b)
	out := make([]byte, secretLen)
	base := big.NewInt(62)
	mod := new(big.Int)
	for i := secretLen - 1; i >= 0; i-- {
		n.DivMod(n, base, mod)
		out[i] = base62[mod.Int64()]
	}
	return string(out)
}

// Parse splits a token into id and secret, checking length and alphabet
// exactly. It does not consult the store.
func Parse(s string) (Token, error) {
	if len(s) != TokenLen || !strings.HasPrefix(s, Prefix) {
		return Token{}, ErrMalformed
	}
	rest := s[len(Prefix):]
	id, secret := rest[:idLen], rest[idLen+1:]
	if rest[idLen] != '_' || !ValidID(id) {
		return Token{}, ErrMalformed
	}
	for i := 0; i < len(secret); i++ {
		if strings.IndexByte(base62, secret[i]) < 0 {
			return Token{}, ErrMalformed
		}
	}
	return Token{ID: id, Secret: secret}, nil
}

// ValidID reports whether s has the shape of a key id.
func ValidID(s string) bool {
	if len(s) != idLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// hashEqual compares two hex hashes in constant time.
func hashEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
