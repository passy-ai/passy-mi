package gateway

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Where an imported subscription login is kept.
//
// Not the login Keychain, and the reason is worth stating plainly. The Keychain is the right
// place for a secret in principle, but a headless helper whose code signature changes on
// every build is a stranger to it: the first read or write after a rebuild blocks on an
// authorisation dialog that nobody is there to answer, and the request that triggered it
// hangs instead of failing. A gateway that wedges when it is rebuilt is worse than a file.
//
// What is stored here is a copy of a token that already sits in plaintext on this machine,
// in the CLI's own credential file (`~/.claude/.credentials.json` and friends, mode 0600).
// Copying it into another 0600 file in this app's directory adds no new exposure, and the
// file is readable only by the user who already owns the original.

// credentialPath is where one connection's subscription bundle lives.
func (s *Server) credentialPath(keyID string) string {
	dir := filepath.Dir(s.cfg.Store.Path())
	return filepath.Join(dir, "credentials", keyID+".json")
}

// readSubscription reads a stored bundle.
func (s *Server) readSubscription(keyID string) (string, error) {
	data, err := os.ReadFile(s.credentialPath(keyID))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// writeSubscription stores a bundle, creating the directory 0700 and the file 0600: the
// permission is the whole protection, so it is set at creation rather than corrected after.
func (s *Server) writeSubscription(keyID, bundle string) error {
	path := s.credentialPath(keyID)
	if keyID == "" || strings.ContainsAny(keyID, "/\\") {
		return errors.New("refusing to write a credential outside the credential directory")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(bundle), 0o600)
}

// removeSubscription deletes a bundle when its connection is removed, so a removed provider
// does not leave a live token behind on disk.
func (s *Server) removeSubscription(keyID string) error {
	if keyID == "" {
		return nil
	}
	err := os.Remove(s.credentialPath(keyID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
