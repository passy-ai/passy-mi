package keys

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
)

func testAccount(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "test-" + hex.EncodeToString(b)
}

// The round trip proves the part that matters to the gateway: a secret written once can be
// read back to authenticate an upstream request, and deleting it makes it gone.
func TestKeychainRoundTrip(t *testing.T) {
	store := New()
	account := testAccount(t)
	const secret = "sk-test-0123456789abcdef"

	if err := store.Set(account, secret); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Cleanup(func() { _ = store.Delete(account) })

	got, err := store.Get(account)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got != secret {
		t.Fatalf("read back %q, want the value that was written", got)
	}

	// Writing again replaces rather than duplicating, so a rotated key is not ambiguous.
	if err := store.Set(account, secret+"-v2"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, err = store.Get(account)
	if err != nil || got != secret+"-v2" {
		t.Fatalf("after replace: %q, %v", got, err)
	}

	if err := store.Delete(account); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.Get(account); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: err = %v, want ErrNotFound", err)
	}
	// Deleting twice is fine: the caller's intent is already satisfied.
	if err := store.Delete(account); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestFingerprintIdentifiesWithoutBeingAKey(t *testing.T) {
	a := Fingerprint("sk-one")
	b := Fingerprint("sk-two")
	// Surrounding whitespace is cosmetic: pasting a key with a trailing newline is common.
	if Fingerprint("sk-one") != a || Fingerprint("  sk-one\n") != a {
		t.Fatal("fingerprint is not stable across whitespace")
	}
	if a == b {
		t.Fatal("two different keys share a fingerprint")
	}
	if len(a) != 16 {
		t.Fatalf("fingerprint is %d hex chars, want 16 (8 bytes)", len(a))
	}
	for _, c := range a {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Fatalf("fingerprint %q is not lowercase hex", a)
		}
	}
}
