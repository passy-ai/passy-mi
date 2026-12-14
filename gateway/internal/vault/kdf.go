package vault

import (
	"fmt"

	"golang.org/x/crypto/argon2"
)

// The headless mode derives the master key from a passphrase. Argon2id with these parameters
// costs ~64 MB and a few tens of milliseconds per derivation: enough that an attacker who
// steals vault.enc has to spend real memory and time per guess, cheap enough that a daemon
// start does it once.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 4
	argonKeyLen  = 32
)

func deriveKey(passphrase string, salt []byte) ([]byte, error) {
	if len(salt) < 8 {
		return nil, fmt.Errorf("vault: salt is %d bytes, want at least 8", len(salt))
	}
	return argon2.IDKey([]byte(passphrase), salt, argonTime, argonMemory, argonThreads, argonKeyLen), nil
}
