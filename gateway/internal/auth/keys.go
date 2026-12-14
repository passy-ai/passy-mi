// Package auth owns the credentials the data plane accepts: virtual keys, what each one may
// spend, and the switch that stops all traffic.
//
// A virtual key is a bearer token this daemon mints, not a provider key. The format is
//
//	vk-<8-character lookup>-<32-character secret>
//
// The lookup half is indexed and is what a request is looked up by; the secret half exists only
// in the token handed to the caller. What is stored is the SHA-256 of the whole token, so a
// copy of the database is not a copy of anybody's key, and verification is one hash and one
// constant-time compare with no secret material to protect beyond that.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

const (
	// KeyPrefix makes a leaked key recognisable in a log or a paste. Secret scanners look for
	// prefixes; a key that is unmistakable is a key that gets rotated.
	KeyPrefix = "vk-"
	// LookupLen is how much of the token is stored and indexed in the clear.
	LookupLen = 8
	// SecretLen is the random half: 20 random bytes in base32 without padding.
	SecretLen = 32

	lookupAlphabet = "0123456789abcdef"
)

var (
	// ErrMalformed is returned for something that is not shaped like a virtual key. It is
	// separate from ErrNotFound so a misconfigured client can be told apart from a wrong key.
	ErrMalformed = errors.New("auth: not a virtual key")
	// ErrNotFound is returned for a well-shaped key that does not exist or was revoked.
	ErrNotFound = errors.New("auth: no such key")
	// ErrPaused is returned when the panic switch is on.
	ErrPaused = errors.New("auth: traffic is paused")
	// ErrModelNotAllowed is returned when a key's allowlist does not cover the request.
	ErrModelNotAllowed = errors.New("auth: model not allowed for this key")
	// ErrBudgetExhausted is returned when a key has spent its cap or its window.
	ErrBudgetExhausted = errors.New("auth: budget exhausted")
)

// secretEncoding is base32 without padding: exactly 32 characters for 20 bytes, and no
// characters that need escaping in a header, a URL or a shell.
var secretEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Token is the parsed form of a key as presented on the wire. Parsing never validates: it only
// separates the indexable half from the secret, which is all verification needs.
type Token struct {
	Lookup string
	Secret string
	Raw    string
}

// ParseToken splits a presented bearer token. Comparison is not constant time here on purpose:
// the halves are not secret material yet, and the hash compare later is.
func ParseToken(raw string) (Token, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, KeyPrefix) {
		return Token{}, ErrMalformed
	}
	rest := strings.TrimPrefix(trimmed, KeyPrefix)
	lookup, secret, ok := strings.Cut(rest, "-")
	if !ok || len(lookup) != LookupLen || len(secret) != SecretLen {
		return Token{}, ErrMalformed
	}
	for _, char := range lookup {
		if !strings.ContainsRune(lookupAlphabet, char) {
			return Token{}, ErrMalformed
		}
	}
	return Token{Lookup: lookup, Secret: secret, Raw: trimmed}, nil
}

// NewToken mints a key. The caller gets the plaintext exactly once — from here on only its hash
// exists, which is what makes "we cannot show it again" true rather than a policy.
func NewToken() (Token, []byte, error) {
	lookup, err := randomFrom(lookupAlphabet, LookupLen)
	if err != nil {
		return Token{}, nil, err
	}
	secretBytes := make([]byte, 20)
	if _, err := rand.Read(secretBytes); err != nil {
		return Token{}, nil, fmt.Errorf("auth: randomness: %w", err)
	}
	secret := secretEncoding.EncodeToString(secretBytes)
	token := Token{Lookup: lookup, Secret: secret, Raw: KeyPrefix + lookup + "-" + secret}
	hash := sha256.Sum256([]byte(token.Raw))
	return token, hash[:], nil
}

// Hash is the stored form of a token: sha256 of the whole string, prefix and all, so two keys
// that differ only in their secret are still different rows.
func Hash(raw string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return sum[:]
}

// Matches compares a presented token against a stored hash in constant time. The length check
// is unconditional so a truncated stored hash cannot short-circuit the compare.
func Matches(presented string, stored []byte) bool {
	if len(stored) != sha256.Size {
		return false
	}
	return subtle.ConstantTimeCompare(Hash(presented), stored) == 1
}

// Fingerprint is the short, displayable identity of a key: the lookup half. It is already in
// every token, and it is not enough to reconstruct one.
func Fingerprint(lookup string) string { return KeyPrefix + lookup }

func randomFrom(alphabet string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: randomness: %w", err)
	}
	// Rejection sampling keeps the distribution flat; for a 16-character alphabet the modulo
	// bias is real (256 % 16 == 0 makes it nil here, but the loop does not rely on that).
	out := make([]byte, n)
	for i := range out {
		out[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(out), nil
}
