// Package vault stores the credentials this daemon uses, in one place, behind one interface.
//
// The rule the package exists to enforce: a provider credential is decrypted only long enough
// to be injected into an outbound request. It never reaches a response, a log line, a command
// line (where `ps` shows it to every process on the machine), or the settings document.
//
// Three modes, chosen with VAULT_MODE, because the same daemon runs on three kinds of machine:
//
//	keyring        the OS keyring holds a 32-byte master key; the credentials themselves live
//	               in an AES-256-GCM file. Default. Keyrings on Windows cap a single secret at
//	               ~2560 bytes, which an OAuth bundle with a long refresh token can exceed, so
//	               the keyring holds a key and the file holds the payloads.
//	encrypted_file the same file, with the master key derived from VAULT_PASSPHRASE (Argon2id)
//	               or read from a 0600 keyfile — for headless Linux, WSL and containers, where
//	               there is no D-Bus session and no Secret Service to ask.
//	plaintext      an explicitly chosen, loudly warned mode for a throwaway machine: a 0600
//	               JSON file with no encryption at all.
//
// Every file this package writes is created 0600 and every directory 0700, and both are
// re-tightened on open: a vault whose permissions were widened by a copy, a backup restore or
// an editor is not a vault any more.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Mode names the storage strategy. It is a string so it can be set in the environment and
// read in a log line without a lookup table.
type Mode string

const (
	ModeKeyring       Mode = "keyring"
	ModeEncryptedFile Mode = "encrypted_file"
	ModePlaintext     Mode = "plaintext"
)

const (
	// DefaultService groups this daemon's items in whichever keyring the OS provides, so a
	// person can find them and an uninstall has one thing to remove.
	DefaultService = "passycore"

	vaultFileName = "vault.enc"
	plainFileName = "vault.json"
	metaFileName  = "vault.meta.json"
	keyFileName   = "vault.mek"

	mekAccount = "vault-mek"
	mekSize    = 32
	envelope   = 1
)

var (
	// ErrNotFound is returned for a key that was never stored, or was deleted. Callers branch
	// on this to mean "no credential yet", which is not a failure.
	ErrNotFound = errors.New("vault: secret not found")
	// ErrLocked is returned when the master key cannot be obtained: no keyring, no
	// passphrase, no keyfile. The message says which one was missing.
	ErrLocked = errors.New("vault: master key unavailable")
	// ErrMode is returned for a mode this build does not implement.
	ErrMode = errors.New("vault: unknown mode")
	// ErrKeyringUnavailable is returned by a Keyring on a machine without one.
	ErrKeyringUnavailable = errors.New("vault: no OS keyring on this system")
)

// SecretStore is the whole surface the rest of the daemon sees. It has no notion of provider,
// OAuth or API key: it stores bytes under a name.
type SecretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
	List() ([]string, error)
}

// Moded is implemented by every store Open returns: the daemon reports the active mode in its
// IPC status so a person can see plaintext storage is on.
type Moded interface {
	Mode() Mode
}

// Keyring is the OS keyring, narrowed to three calls. Tests inject one; builds pick the
// platform implementation.
type Keyring interface {
	Get(service, account string) ([]byte, error)
	Set(service, account string, secret []byte) error
	Delete(service, account string) error
}

// Options configures Open. Zero values mean "the documented default", never "off".
type Options struct {
	Mode       Mode     // ModeKeyring when empty
	Dir        string   // os.UserConfigDir()/passycore when empty
	Passphrase string   // encrypted_file: Argon2id input; empty means the keyfile
	Service    string   // DefaultService when empty
	Keyring    Keyring  // the OS keyring; nil means the platform default
	Warn       WarnFunc // nil means the standard logger
}

// WarnFunc receives the one thing a person must not miss: which mode is actually in use.
type WarnFunc func(format string, args ...any)

// Open returns a store in the configured mode, creating the directory and the master key on
// first use.
func Open(opts Options) (SecretStore, error) {
	mode := opts.Mode
	if mode == "" {
		mode = ModeKeyring
	}
	dir := opts.Dir
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("vault: no config directory: %w", err)
		}
		dir = filepath.Join(base, DefaultService)
	}
	warn := opts.Warn
	if warn == nil {
		warn = log.Printf
	}
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}

	switch mode {
	case ModeKeyring:
		kr := opts.Keyring
		if kr == nil {
			var err error
			kr, err = DefaultKeyring()
			if err != nil {
				return nil, fmt.Errorf("%w: %w (set VAULT_MODE=encrypted_file)", ErrLocked, err)
			}
		}
		service := opts.Service
		if service == "" {
			service = DefaultService
		}
		mek, err := keyringMEK(kr, service)
		if err != nil {
			return nil, err
		}
		return openEncryptedFile(dir, mek, "keyring")

	case ModeEncryptedFile:
		mek, err := fileMEK(dir, opts.Passphrase)
		if err != nil {
			return nil, err
		}
		return openEncryptedFile(dir, mek, "encrypted_file")

	case ModePlaintext:
		warn("vault: PLAINTEXT MODE — credentials are stored unencrypted in %s; anyone who can read that file owns every provider account it holds", filepath.Join(dir, plainFileName))
		return openPlainFile(dir)

	default:
		return nil, fmt.Errorf("%w: %q (want keyring, encrypted_file or plaintext)", ErrMode, mode)
	}
}

// FromEnv is Open with the environment deciding the mode, which is how the daemon and the
// desktop clients agree without either of them carrying a flag the other must pass.
func FromEnv() (SecretStore, error) {
	return Open(Options{
		Mode:       Mode(os.Getenv("VAULT_MODE")),
		Dir:        os.Getenv("VAULT_DIR"),
		Passphrase: os.Getenv("VAULT_PASSPHRASE"),
	})
}

// Mode reports the storage strategy in use.
func ModeOf(store SecretStore) Mode {
	if moded, ok := store.(Moded); ok {
		return moded.Mode()
	}
	return ""
}

// ---------------------------------------------------------------------------
// The encrypted file: a JSON envelope whose values are AES-256-GCM seals.

type storedEntry struct {
	Nonce string `json:"nonce,omitempty"`
	Value string `json:"value"`
}

type fileEnvelope struct {
	Version int                    `json:"version"`
	KDF     string                 `json:"kdf,omitempty"`
	Entries map[string]storedEntry `json:"entries"`
}

type fileStore struct {
	path    string // vault.enc or vault.json
	mode    Mode
	gcm     cipher.AEAD // nil in plaintext mode
	kdf     string
	mu      sync.Mutex
	entries map[string]storedEntry
}

func openEncryptedFile(dir string, mek []byte, kdf string) (SecretStore, error) {
	if len(mek) != mekSize {
		return nil, fmt.Errorf("%w: master key is %d bytes, want %d", ErrLocked, len(mek), mekSize)
	}
	block, err := aes.NewCipher(mek)
	if err != nil {
		return nil, fmt.Errorf("vault: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("vault: gcm: %w", err)
	}
	store := &fileStore{
		path:    filepath.Join(dir, vaultFileName),
		mode:    ModeEncryptedFile,
		gcm:     gcm,
		kdf:     kdf,
		entries: map[string]storedEntry{},
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func openPlainFile(dir string) (SecretStore, error) {
	store := &fileStore{
		path:    filepath.Join(dir, plainFileName),
		mode:    ModePlaintext,
		entries: map[string]storedEntry{},
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (f *fileStore) Mode() Mode { return f.mode }

// load reads the file, tightening its permissions first: a vault that was copied with 0644 is
// not a vault, and re-asserting 0600 here is cheaper than trusting every path that can copy it.
func (f *fileStore) load() error {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vault: read %s: %w", filepath.Base(f.path), err)
	}
	if err := enforcePrivate(f.path, f.mode); err != nil {
		return err
	}
	var doc fileEnvelope
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("vault: %s is not a vault file: %w", filepath.Base(f.path), err)
	}
	if doc.Version != envelope {
		return fmt.Errorf("vault: %s has version %d, this build writes %d", filepath.Base(f.path), doc.Version, envelope)
	}
	if doc.Entries != nil {
		f.entries = doc.Entries
	}
	return nil
}

// persist writes the whole envelope through a temporary file. A half-written vault is a
// machine whose credentials are gone, so the replace is atomic and the temp file is private
// from the moment it exists, not from the moment it is renamed.
func (f *fileStore) persist() error {
	doc := fileEnvelope{Version: envelope, KDF: f.kdf, Entries: f.entries}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(f.path, data)
}

func (f *fileStore) Get(key string) ([]byte, error) {
	if key == "" {
		return nil, errors.New("vault: empty key")
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	entry, ok := f.entries[key]
	if !ok {
		return nil, ErrNotFound
	}
	raw, err := base64.StdEncoding.DecodeString(entry.Value)
	if err != nil {
		return nil, fmt.Errorf("vault: entry %q is not base64: %w", key, err)
	}
	if f.gcm == nil {
		return raw, nil
	}
	nonce, err := base64.StdEncoding.DecodeString(entry.Nonce)
	if err != nil {
		return nil, fmt.Errorf("vault: entry %q has no nonce: %w", key, err)
	}
	// The key name is authenticated, not just stored beside the value: a ciphertext moved to
	// another entry would otherwise decrypt into the wrong provider's slot.
	plain, err := f.gcm.Open(nil, nonce, raw, []byte(key))
	if err != nil {
		return nil, fmt.Errorf("vault: entry %q failed to decrypt (wrong master key?): %w", key, err)
	}
	return plain, nil
}

func (f *fileStore) Set(key string, value []byte) error {
	if key == "" {
		return errors.New("vault: empty key")
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	entry := storedEntry{Value: base64.StdEncoding.EncodeToString(value)}
	if f.gcm != nil {
		nonce := make([]byte, f.gcm.NonceSize())
		if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
			return fmt.Errorf("vault: nonce: %w", err)
		}
		entry.Nonce = base64.StdEncoding.EncodeToString(nonce)
		entry.Value = base64.StdEncoding.EncodeToString(f.gcm.Seal(nil, nonce, value, []byte(key)))
	}
	previous, had := f.entries[key]
	f.entries[key] = entry
	if err := f.persist(); err != nil {
		// The file is the truth; leaving the in-memory map ahead of it would serve a secret
		// that does not survive a restart.
		if had {
			f.entries[key] = previous
		} else {
			delete(f.entries, key)
		}
		return err
	}
	return nil
}

func (f *fileStore) Delete(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.entries[key]; !ok {
		return nil
	}
	previous := f.entries[key]
	delete(f.entries, key)
	if err := f.persist(); err != nil {
		f.entries[key] = previous
		return err
	}
	return nil
}

func (f *fileStore) List() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.entries))
	for key := range f.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

// ---------------------------------------------------------------------------
// The master key.

func keyringMEK(kr Keyring, service string) ([]byte, error) {
	secret, err := kr.Get(service, mekAccount)
	if err == nil {
		if len(secret) != mekSize {
			return nil, fmt.Errorf("%w: keyring item %q/%q is %d bytes, want %d", ErrLocked, service, mekAccount, len(secret), mekSize)
		}
		return secret, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: %w — set VAULT_MODE=encrypted_file to use a passphrase or keyfile instead", ErrLocked, err)
	}
	mek := make([]byte, mekSize)
	if _, err := io.ReadFull(rand.Reader, mek); err != nil {
		return nil, fmt.Errorf("vault: master key: %w", err)
	}
	if err := kr.Set(service, mekAccount, mek); err != nil {
		return nil, fmt.Errorf("%w: could not store the master key in the keyring: %w — set VAULT_MODE=encrypted_file to use a passphrase or keyfile instead", ErrLocked, err)
	}
	return mek, nil
}

// fileMEK is the headless path: a passphrase, or a keyfile this package makes and locks down.
func fileMEK(dir, passphrase string) ([]byte, error) {
	if passphrase != "" {
		meta, err := readMeta(dir)
		if err != nil {
			return nil, err
		}
		if meta.Salt == "" {
			salt := make([]byte, 16)
			if _, err := io.ReadFull(rand.Reader, salt); err != nil {
				return nil, err
			}
			meta = metaDoc{KDF: "argon2id", Salt: base64.StdEncoding.EncodeToString(salt)}
			if err := writeMeta(dir, meta); err != nil {
				return nil, err
			}
		}
		salt, err := base64.StdEncoding.DecodeString(meta.Salt)
		if err != nil {
			return nil, fmt.Errorf("vault: salt: %w", err)
		}
		return deriveKey(passphrase, salt)
	}

	path := filepath.Join(dir, keyFileName)
	if data, err := os.ReadFile(path); err == nil {
		if err := enforcePrivate(path, ModeEncryptedFile); err != nil {
			return nil, err
		}
		if len(data) != mekSize {
			return nil, fmt.Errorf("%w: %s is %d bytes, want %d", ErrLocked, keyFileName, len(data), mekSize)
		}
		return data, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("vault: read %s: %w", keyFileName, err)
	}

	mek := make([]byte, mekSize)
	if _, err := io.ReadFull(rand.Reader, mek); err != nil {
		return nil, err
	}
	if err := writePrivate(path, mek); err != nil {
		return nil, err
	}
	return mek, nil
}

type metaDoc struct {
	KDF  string `json:"kdf"`
	Salt string `json:"salt"`
}

func readMeta(dir string) (metaDoc, error) {
	path := filepath.Join(dir, metaFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return metaDoc{}, nil
	}
	if err != nil {
		return metaDoc{}, err
	}
	var meta metaDoc
	if err := json.Unmarshal(data, &meta); err != nil {
		return metaDoc{}, fmt.Errorf("vault: %s: %w", metaFileName, err)
	}
	return meta, nil
}

func writeMeta(dir string, meta metaDoc) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(filepath.Join(dir, metaFileName), data)
}
