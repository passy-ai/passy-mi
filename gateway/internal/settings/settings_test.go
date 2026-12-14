package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstRunCreatesASecretAndAFileNobodyElseCanRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.json")
	store, err := LoadAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.GatewayKey()) != 64 {
		t.Fatalf("gateway key is %d chars, want 64 hex", len(store.GatewayKey()))
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("settings.json mode = %o, want 600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("config dir mode = %o, want 700", perm)
	}
}

// The one rule the file exists to keep: it references secrets, it never contains them.
func TestSettingsHoldReferencesNotSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := LoadAt(path)
	if err != nil {
		t.Fatal(err)
	}
	const realSecret = "sk-proj-SUPERSECRET-do-not-write-me"
	if err := store.Update(func(s *Settings) error {
		s.Providers = append(s.Providers, Provider{
			ID: "id1", Name: "work", Kind: "openai", BaseURL: "https://api.openai.com/v1",
			KeyID: "id1", Fingerprint: "a1b2c3d4e5f60718",
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), realSecret) {
		t.Fatal("a provider secret reached settings.json")
	}
	if !strings.Contains(string(raw), "a1b2c3d4e5f60718") {
		t.Fatal("the fingerprint should be in the file: it is how a key is identified without being one")
	}

	// And the document must be valid JSON a human can edit.
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v", err)
	}
}

func TestMalformedFileIsAnErrorNotAnOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"gateway_key": "abc",}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAt(path); err == nil {
		t.Fatal("a malformed settings file was accepted; that silently loses the user's providers")
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "abc") {
		t.Fatal("the malformed file was rewritten")
	}
}

func TestUpdateIsAtomicOnFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := LoadAt(path)
	if err != nil {
		t.Fatal(err)
	}
	before := store.GatewayKey()

	err = store.Update(func(s *Settings) error {
		s.GatewayKey = "mutated"
		return errTest
	})
	if err == nil {
		t.Fatal("Update swallowed the callback's error")
	}
	if store.GatewayKey() != before {
		t.Fatal("a failed update left the in-memory state changed")
	}
}

// Criterion: a write from this process cannot undo a write from the other one. The panel
// archives a card; the gateway then saves an unrelated setting from the copy it read at
// boot; the archive has to survive.
func TestUpdateReadsTheFileRatherThanItsBootCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := LoadAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *Settings) error {
		s.Cards = []Card{{ID: "c1", Name: "one", Token: "me_one"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The panel's write, on disk, behind this store's back.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	cards, _ := doc["cards"].([]any)
	card, _ := cards[0].(map[string]any)
	card["archived"] = true
	body, err := marshalForTest(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}

	// The gateway's next write, for something else entirely.
	if err := store.Update(func(s *Settings) error {
		s.Port = 4567
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if got := store.Snapshot(); len(got.Cards) != 1 || !got.Cards[0].Archived {
		t.Fatalf("cards = %+v, want the archived card kept", got.Cards)
	}
	if got := store.Snapshot().Port; got != 4567 {
		t.Fatalf("port = %d, want the new value", got)
	}
}

func marshalForTest(v any) ([]byte, error) {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

var errTest = &testError{}

type testError struct{}

func (e *testError) Error() string { return "nope" }
