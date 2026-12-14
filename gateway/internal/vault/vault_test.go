package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKeyring is an in-memory OS keyring. The real one belongs to whoever runs the tests.
type fakeKeyring struct {
	items map[string][]byte
	fail  error
}

func newFakeKeyring() *fakeKeyring { return &fakeKeyring{items: map[string][]byte{}} }

func (f *fakeKeyring) key(service, account string) string { return service + "\x00" + account }

func (f *fakeKeyring) Get(service, account string) ([]byte, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	value, ok := f.items[f.key(service, account)]
	if !ok {
		return nil, ErrNotFound
	}
	return value, nil
}

func (f *fakeKeyring) Set(service, account string, secret []byte) error {
	if f.fail != nil {
		return f.fail
	}
	f.items[f.key(service, account)] = append([]byte(nil), secret...)
	return nil
}

func (f *fakeKeyring) Delete(service, account string) error {
	delete(f.items, f.key(service, account))
	return nil
}

func warnings() (WarnFunc, *[]string) {
	var seen []string
	return func(format string, args ...any) {
		seen = append(seen, format)
	}, &seen
}

func perms(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

// Criterion: the encrypted vault and its directory are owner-only, from the first write.
func TestEncryptedVaultIsOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	store, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Set("openai/oauth", []byte(`{"access_token":"sk-secret"}`)); err != nil {
		t.Fatalf("set: %v", err)
	}

	if got := perms(t, filepath.Join(dir, vaultFileName)); got != 0o600 {
		t.Fatalf("vault file mode = %04o, want 0600", got)
	}
	if got := perms(t, filepath.Join(dir, keyFileName)); got != 0o600 {
		t.Fatalf("keyfile mode = %04o, want 0600", got)
	}
	if got := perms(t, dir); got != 0o700 {
		t.Fatalf("vault dir mode = %04o, want 0700", got)
	}
}

// Criterion: a vault whose permissions were widened is narrowed on open, not trusted.
func TestWidenedVaultIsNarrowedOnOpen(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("k", []byte("v")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, vaultFileName)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := perms(t, path); got != 0o600 {
		t.Fatalf("reopened vault mode = %04o, want 0600", got)
	}
	if got := perms(t, dir); got != 0o700 {
		t.Fatalf("reopened dir mode = %04o, want 0700", got)
	}
	if _, err := reopened.Get("k"); err != nil {
		t.Fatalf("a narrowed vault must still open: %v", err)
	}
}

// Criterion: values round-trip, and the file on disk holds none of them in the clear.
func TestEncryptedVaultRoundTripAndNoPlaintextOnDisk(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(`{"access_token":"sk-ant-oat-very-secret","refresh_token":"sk-ant-ort-rotating"}`)
	if err := store.Set("anthropic/claude-code", secret); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("openai/api-key", []byte("sk-live-123")); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, vaultFileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"sk-ant-oat", "sk-ant-ort", "sk-live-123", "access_token"} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("the vault file contains %q in the clear", forbidden)
		}
	}

	got, err := store.Get("anthropic/claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatalf("round trip changed the value: %s", got)
	}
	keys, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "anthropic/claude-code" || keys[1] != "openai/api-key" {
		t.Fatalf("list = %v, want sorted keys", keys)
	}
	if err := store.Delete("openai/api-key"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("openai/api-key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted key still readable: %v", err)
	}
	if err := store.Delete("openai/api-key"); err != nil {
		t.Fatalf("deleting twice must be idempotent: %v", err)
	}
}

// Criterion: the key name is authenticated. Moving a ciphertext to another entry must fail,
// because otherwise a value could be replayed into the wrong provider's slot.
func TestCiphertextCannotMoveBetweenEntries(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("openai", []byte("openai-token")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("anthropic", []byte("anthropic-token")); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, vaultFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc fileEnvelope
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Entries["anthropic"] = doc.Entries["openai"]
	moved, _ := json.Marshal(doc)
	if err := os.WriteFile(path, moved, 0o600); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Get("anthropic"); err == nil {
		t.Fatal("a ciphertext moved to another entry decrypted; the key name is not authenticated")
	}
}

// Criterion: a different passphrase is a different vault, and says so by name.
func TestWrongPassphraseFails(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir, Passphrase: "correct horse"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("k", []byte("v")); err != nil {
		t.Fatal(err)
	}

	wrong, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir, Passphrase: "battery staple"})
	if err != nil {
		t.Fatalf("opening with the wrong passphrase must still open the file: %v", err)
	}
	if _, err := wrong.Get("k"); err == nil {
		t.Fatal("the wrong passphrase decrypted an entry")
	}
	if _, err := wrong.Get("k"); !strings.Contains(err.Error(), "wrong master key") {
		t.Fatalf("the error does not say what is wrong: %v", err)
	}
}

// Criterion: the keyfile path is reproducible — the same directory opens the same vault.
func TestKeyfilePersistsAcrossOpens(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Set("k", []byte("v")); err != nil {
		t.Fatal(err)
	}
	second, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := second.Get("k"); err != nil || string(got) != "v" {
		t.Fatalf("second open could not read the vault: %q %v", got, err)
	}
}

// Criterion: keyring mode keeps only the master key in the keyring, and the payload in the
// encrypted file — the Windows Credential Manager limit is why.
func TestKeyringModeStoresOnlyTheMasterKey(t *testing.T) {
	dir := t.TempDir()
	kr := newFakeKeyring()
	warn, _ := warnings()

	store, err := Open(Options{Mode: ModeKeyring, Dir: dir, Keyring: kr, Service: "test-svc", Warn: warn})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	secret := []byte(`{"access_token":"` + strings.Repeat("a", 4000) + `"}`)
	if err := store.Set("openai/oauth", secret); err != nil {
		t.Fatal(err)
	}

	mek, ok := kr.items[kr.key("test-svc", mekAccount)]
	if !ok {
		t.Fatal("the master key was not stored in the keyring")
	}
	if len(mek) != mekSize {
		t.Fatalf("master key is %d bytes, want %d", len(mek), mekSize)
	}
	for _, value := range kr.items {
		if len(value) > mekSize {
			t.Fatalf("the keyring holds a %d-byte payload; only the master key belongs there", len(value))
		}
	}

	reopened, err := Open(Options{Mode: ModeKeyring, Dir: dir, Keyring: kr, Service: "test-svc", Warn: warn})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get("openai/oauth")
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("a 4 KB OAuth bundle did not survive keyring mode: %v", err)
	}
}

// Criterion: plaintext mode warns, loudly and by name.
func TestPlaintextWarnsAndIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	var seen []string
	warn := func(format string, args ...any) { seen = append(seen, format) }

	store, err := Open(Options{Mode: ModePlaintext, Dir: dir, Warn: warn})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("k", []byte("v")); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 || !strings.Contains(seen[0], "PLAINTEXT") {
		t.Fatalf("plaintext mode did not warn: %v", seen)
	}
	if got := perms(t, filepath.Join(dir, plainFileName)); got != 0o600 {
		t.Fatalf("plaintext vault mode = %04o, want 0600", got)
	}
	if got, err := store.Get("k"); err != nil || string(got) != "v" {
		t.Fatalf("plaintext round trip: %q %v", got, err)
	}
}

// Criterion: a mode nobody implemented is a startup error, not a silent fallback.
func TestUnknownModeIsRejected(t *testing.T) {
	if _, err := Open(Options{Mode: Mode("postgres"), Dir: t.TempDir()}); !errors.Is(err, ErrMode) {
		t.Fatalf("want ErrMode, got %v", err)
	}
}

// Criterion: a keyring that is missing is reported as the master key being unavailable, with
// the alternative named — this is the error a headless Linux user will actually hit.
func TestMissingKeyringNamesTheWayOut(t *testing.T) {
	_, err := Open(Options{
		Mode:    ModeKeyring,
		Dir:     t.TempDir(),
		Keyring: &fakeKeyring{fail: ErrKeyringUnavailable},
	})
	if err == nil {
		t.Fatal("a failing keyring must not be papered over")
	}
	if !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), "VAULT_MODE=encrypted_file") {
		t.Fatalf("error = %v, want ErrLocked naming VAULT_MODE=encrypted_file", err)
	}
}

// A vault file from a newer version is refused rather than misread.
func TestFutureVersionIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := writePrivate(filepath.Join(dir, vaultFileName), []byte(`{"version":99,"entries":{}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Options{Mode: ModeEncryptedFile, Dir: dir}); err == nil {
		t.Fatal("a vault file with an unknown version was opened")
	}
}
