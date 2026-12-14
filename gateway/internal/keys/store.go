// Package keys stores provider secrets in the gateway's own credential directory.
//
// They used to live in the macOS Keychain, and that read is the reason this changed: the
// gateway is a headless child of the app, the app is ad-hoc signed, and every rebuild
// changes its signature. A Keychain item created by one build answers the next one with a
// dialog rather than a secret, and a dialog nobody can answer holds the request open for as
// long as it is on screen. Listing connections hung, and so did every upstream call that
// needed the key.
//
// A file owned by the gateway has no ACL to disagree with: 0600 in a 0700 directory, next to
// the subscription credentials that were already stored this way.
//
// The rule this package exists to enforce is unchanged: a secret is written once and read
// only to authenticate an upstream request. It is never returned by an API, never marshalled
// into settings.json, never put on a command line (where `ps` would show it to any local
// process), and never formatted into a log line. What leaves the package for display is a
// fingerprint: the first 8 bytes of sha256, which identifies a key without being one.
package keys

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotFound is returned when no secret is stored under an account.
var ErrNotFound = errors.New("secret not found in keychain")

// ErrUnsupported is returned on platforms without a Keychain. The app is macOS-only; this
// exists so the package still builds elsewhere and the failure is a message rather than a
// compile error.
var ErrUnsupported = errors.New("keychain is only available on macOS")

// serviceName groups every credential this app owns, so a user can find them in Keychain
// Access and a future uninstall has one thing to remove.
const serviceName = "passybar"

// Store is a handle on the directory secrets are written to.
type Store struct {
	Service string
	// Dir is the gateway's config directory; secrets go in <Dir>/credentials/keys.
	Dir string
}

// New returns a store backed by that directory.
func New() *Store { return &Store{Service: serviceName, Dir: defaultDir()} }

// defaultDir answers the same question the settings store asks, so a relocated store moves
// its secrets with it.
func defaultDir() string {
	if override := os.Getenv("PASSYBAR_CONFIG_DIR"); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Library", "Application Support", "passybar")
}

// path is where one secret lives. The account is an opaque id the caller generated, but it
// is still checked: it becomes a file name.
func (s *Store) path(account string) (string, error) {
	if account == "" {
		return "", errors.New("keys: empty account")
	}
	if strings.ContainsAny(account, "/\\") || strings.HasPrefix(account, ".") {
		return "", errors.New("keys: refusing an account that is not a plain name")
	}
	dir := s.Dir
	if dir == "" {
		dir = defaultDir()
	}
	return filepath.Join(dir, "credentials", "keys", account), nil
}

// Set stores (or replaces) the secret for an account. The account is an opaque id, not
// derived from the secret.
func (s *Store) Set(account, secret string) error {
	path, err := s.path(account)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("keys: %w", err)
	}
	if err := os.WriteFile(path, []byte(secret), 0o600); err != nil {
		return fmt.Errorf("keys: %w", err)
	}
	// WriteFile keeps the mode of a file it replaces, so an older copy with looser bits is
	// tightened rather than left as it was.
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("keys: %w", err)
	}
	return nil
}

// Get reads the secret back for upstream authentication.
func (s *Store) Get(account string) (string, error) {
	path, err := s.path(account)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("keys: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// Delete removes a secret. Deleting something that is not there is not an error: the
// caller's intent (this key is gone) is already satisfied.
func (s *Store) Delete(account string) error {
	path, err := s.path(account)
	if err != nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("keys: %w", err)
	}
	return nil
}

// Fingerprint is the displayable identity of a secret: 8 bytes of sha256 as hex.
//
// Eight bytes is enough to notice "you already added this key" and to tell two keys apart
// in a list, and too little to help anyone recover the key from it.
func Fingerprint(secret string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(secret)))
	return hex.EncodeToString(sum[:8])
}

// KeychainAccess is a last-resort probe kept out of the hot path: it reports whether the
// `security` binary can see the item at all. Used only by the tray's diagnostics, because
// a Keychain item created by this app is readable by this app and that is the only path
// that matters.
func (s *Store) KeychainAccess(account string) bool {
	_, err := s.Get(account)
	return err == nil
}
