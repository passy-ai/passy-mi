//go:build linux

package vault

import (
	"errors"

	"github.com/zalando/go-keyring"
)

// DefaultKeyring is the freedesktop Secret Service, reached over the session D-Bus. A headless
// machine, a container and WSL usually have no session bus: the error there is ErrKeyringUnavailable,
// and the message points at VAULT_MODE=encrypted_file rather than leaving the user to guess.
func DefaultKeyring() (Keyring, error) {
	return secretServiceKeyring{}, nil
}

type secretServiceKeyring struct{}

func (secretServiceKeyring) Get(service, account string) ([]byte, error) {
	secret, err := keyring.Get(service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, ErrKeyringUnavailable
	}
	return []byte(secret), nil
}

func (secretServiceKeyring) Set(service, account string, secret []byte) error {
	if err := keyring.Set(service, account, string(secret)); err != nil {
		return errors.Join(ErrKeyringUnavailable, err)
	}
	return nil
}

func (secretServiceKeyring) Delete(service, account string) error {
	if err := keyring.Delete(service, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}
