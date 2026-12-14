//go:build darwin

package vault

import (
	"errors"

	"github.com/mnfst/llm-gateway/internal/keys"
)

// DefaultKeyring is the macOS Keychain, through Security.framework rather than through the
// `security` command: this daemon is a login item that may be asked for a key before the
// screen is unlocked, and a subprocess cannot use the unlocked-once-locked-again semantics the
// framework call gets (see the accessibility attribute in internal/keys).
func DefaultKeyring() (Keyring, error) {
	return darwinKeyring{}, nil
}

type darwinKeyring struct{}

func (darwinKeyring) store(service string) *keys.Store { return &keys.Store{Service: service} }

func (k darwinKeyring) Get(service, account string) ([]byte, error) {
	secret, err := k.store(service).Get(account)
	if errors.Is(err, keys.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return []byte(secret), nil
}

func (k darwinKeyring) Set(service, account string, secret []byte) error {
	return k.store(service).Set(account, string(secret))
}

func (k darwinKeyring) Delete(service, account string) error {
	return k.store(service).Delete(account)
}
