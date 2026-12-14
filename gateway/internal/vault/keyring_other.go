//go:build !darwin && !linux && !windows

package vault

// DefaultKeyring is unavailable on this platform; the daemon still runs with
// VAULT_MODE=encrypted_file or plaintext.
func DefaultKeyring() (Keyring, error) {
	return nil, ErrKeyringUnavailable
}
