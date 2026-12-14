//go:build windows

package vault

import (
	"errors"

	"github.com/zalando/go-keyring"
)

// DefaultKeyring is the Windows Credential Manager.
//
// It holds the master key only. A Credential Manager blob is capped (a few kilobytes), which a
// long OAuth bundle with a refresh token can exceed — that limit is the reason the payloads
// live in the encrypted file and the keyring is reduced to one 32-byte secret.
func DefaultKeyring() (Keyring, error) {
	return credentialManagerKeyring{}, nil
}

type credentialManagerKeyring struct{}

func (credentialManagerKeyring) Get(service, account string) ([]byte, error) {
	secret, err := keyring.Get(service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return []byte(secret), nil
}

func (credentialManagerKeyring) Set(service, account string, secret []byte) error {
	return keyring.Set(service, account, string(secret))
}

func (credentialManagerKeyring) Delete(service, account string) error {
	if err := keyring.Delete(service, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}
