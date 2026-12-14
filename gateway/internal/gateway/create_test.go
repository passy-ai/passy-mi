package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// criterion: re-adding a key to a custom endpoint you already have replaces that connection's
// key instead of refusing the write.
//
// The panel's plus asks for a name, an address and a token, and the person types the name of
// the connection already on the page: "demo", because that is what the endpoint is called.
// Refusing that with "a connection named "demo" already exists" made the first attempt fail
// and the second (made from the row, where the key field is) succeed, which reads as a broken
// button. The same name at the same address is one connection.
func TestSameNameAndAddressReplacesTheKey(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey

	first := h.create(t, key, `{"provider":"custom","name":"demo","baseUrl":"http://127.0.0.1:8341/v1","token":"first-token-0001"}`)
	if first["replaced"] != false {
		t.Fatalf("first create answered replaced=%v, want false", first["replaced"])
	}
	id, _ := first["id"].(string)
	if id == "" {
		t.Fatal("first create returned no id")
	}

	// The same connection, a new key.
	second := h.create(t, key, `{"provider":"custom","name":"demo","baseUrl":"http://127.0.0.1:8341/v1/","token":"second-token-0002"}`)
	if second["replaced"] != true {
		t.Fatalf("re-adding the same endpoint answered replaced=%v, want true", second["replaced"])
	}
	if second["id"] != id {
		t.Fatalf("re-adding made a second connection: %s vs %s", second["id"], id)
	}
	if got := countProviders(h, "demo"); got != 1 {
		t.Fatalf("providers named demo = %d, want 1", got)
	}
	// The stored secret is the new one, and its fingerprint is the one a later press of the
	// same key has to be recognised by.
	if secret, err := h.srv.cfg.Keys.Get(id); err != nil || secret != "second-token-0002" {
		t.Fatalf("stored secret = %q (%v), want the new key", secret, err)
	}
	for _, p := range h.store.Snapshot().Providers {
		if p.ID != id {
			continue
		}
		if p.Tail != "0002" {
			t.Errorf("tail = %q, want 0002", p.Tail)
		}
		if p.Fingerprint == "" {
			t.Error("fingerprint was not recorded for the replaced key")
		}
	}
}

// criterion: a taken name at a different address is still a refusal, and the refusal writes
// nothing: a key left in the keychain for a provider that was never made is a secret nobody
// can see or delete from the panel.
func TestATakenNameAtAnotherAddressIsRefusedAndStoresNoKey(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey
	before := len(h.store.Snapshot().Providers)

	resp := h.post(t, "/v1/providers", `{"provider":"custom","name":"demo","baseUrl":"http://127.0.0.1:8341/v1","token":"first-token-0001"}`, key)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first create = %d, want 200", resp.StatusCode)
	}

	resp = h.post(t, "/v1/providers", `{"provider":"custom","name":"demo","baseUrl":"http://127.0.0.1:9999/v1","token":"other-token-0003"}`, key)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("same name at another address = %d, want 409", resp.StatusCode)
	}
	if got := len(h.store.Snapshot().Providers); got != before+1 {
		t.Fatalf("providers = %d, want %d: the refusal wrote one", got, before+1)
	}
	// Every stored key still belongs to a provider.
	for _, p := range h.store.Snapshot().Providers {
		if _, err := h.srv.cfg.Keys.Get(p.KeyID); err != nil {
			t.Errorf("provider %s has no key: %v", p.Name, err)
		}
	}
}

// criterion: a base URL typed without a scheme is stored with one. "127.0.0.1:8341/v1" is what
// a person types, and stored verbatim every call from that connection failed with "unsupported
// protocol scheme" while the row on the page looked healthy.
func TestABaseURLWithoutASchemeGetsOne(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey

	cases := map[string]string{
		"127.0.0.1:8341/v1":      "http://127.0.0.1:8341/v1",
		"localhost:8341/v1":      "http://localhost:8341/v1",
		"192.168.1.9:8080/v1":    "http://192.168.1.9:8080/v1",
		"api.example.com/v1":     "https://api.example.com/v1",
		"https://keep.example/x": "https://keep.example/x",
	}
	for typed, want := range cases {
		body, _ := json.Marshal(map[string]string{
			"provider": "custom", "name": "url " + typed, "baseUrl": typed, "token": "token-" + strings.ReplaceAll(typed, "/", "-"),
		})
		created := h.create(t, key, string(body))
		id, _ := created["id"].(string)
		var got string
		for _, p := range h.store.Snapshot().Providers {
			if p.ID == id {
				got = p.BaseURL
			}
		}
		if got != want {
			t.Errorf("%q stored as %q, want %q", typed, got, want)
		}
	}
}

// create posts one provider and decodes its data, failing the test on a non-200.
func (h *harness) create(t *testing.T, key, body string) map[string]any {
	t.Helper()
	resp := h.post(t, "/v1/providers", body, key)
	defer resp.Body.Close()
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %d: %v", resp.StatusCode, out)
	}
	// These tests write to the real login keychain, as the app does. A provider left there
	// after the test is a secret the developer cannot see or delete from the panel.
	if id, ok := out.Data["id"].(string); ok && id != "" {
		t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete(id) })
	}
	return out.Data
}

func countProviders(h *harness, name string) int {
	n := 0
	for _, p := range h.store.Snapshot().Providers {
		if p.Name == name {
			n++
		}
	}
	return n
}

// criterion: a URL stored where a key belongs is named as one. The custom form has two boxes a
// tab apart and both take a paste, and the create that accepted it saved a connection that
// looked healthy and answered nothing.
func TestAnAddressIsRefusedAsAKey(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey

	body := `{"provider":"custom","name":"Demo","baseUrl":"http://127.0.0.1:8341/v1","token":"http://127.0.0.1:8341/v1"}`
	resp := h.post(t, "/v1/providers", body, key)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create answered %d, want 400", resp.StatusCode)
	}
	if got := countProviders(h, "Demo"); got != 0 {
		t.Errorf("a refused create stored %d providers", got)
	}

	// And a connection saved before the guard reports itself as one the panel cannot use.
	secret := "http://127.0.0.1:8341/v1"
	if err := h.srv.cfg.Keys.Set("legacy-address", secret); err != nil {
		t.Fatalf("seed key: %v", err)
	}
	if err := h.store.Update(func(next *settings.Settings) error {
		next.Providers = append(next.Providers, settings.Provider{
			ID: "legacy-address", Name: "Legacy", Kind: "custom", KeyID: "legacy-address",
			BaseURL: secret, Auth: "byok",
		})
		return nil
	}); err != nil {
		t.Fatalf("store legacy provider: %v", err)
	}

	for _, row := range providerRows(t, h.srv) {
		if row["name"] != "Legacy" {
			continue
		}
		if got, _ := row["key_state"].(string); got != "invalid" {
			t.Errorf("key_state %q, want invalid", got)
		}
		if got, _ := row["tail"].(string); got != "" {
			t.Errorf("tail %q, want empty: an address is not a key to mask", got)
		}
		return
	}
	t.Fatal("Legacy did not reach /v1/providers")
}

// criterion: replacing a connection's key replaces what the row says about it too. The tail
// beside the name is read off the key, and the replace path wrote the fingerprint while leaving
// the old key's last four characters on the page: the demo connection held a real `zv_` key and still printed
// `1/v1`, the tail of the address that had been saved in the key box first.
func TestReplacingAKeyReplacesItsTail(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey

	resp := h.post(t, "/v1/providers",
		`{"provider":"custom","name":"Demo","baseUrl":"http://127.0.0.1:8341/v1","token":"first-key-1/v1"}`, key)
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.Data.ID == "" {
		t.Fatal("create returned no id")
	}

	// The address the form invites, in the field where the key belongs.
	body := `{"token":"http://127.0.0.1:8341/v1"}`
	put := h.request(t, http.MethodPut, "/v1/providers/"+created.Data.ID+"/key", body, key)
	put.Body.Close()
	if put.StatusCode != http.StatusBadRequest {
		t.Errorf("an address as a key answered %d, want 400", put.StatusCode)
	}

	put = h.request(t, http.MethodPut, "/v1/providers/"+created.Data.ID+"/key", `{"token":"zv_second-key-9abc"}`, key)
	put.Body.Close()
	if put.StatusCode != http.StatusOK {
		t.Fatalf("replace answered %d", put.StatusCode)
	}
	for _, row := range providerRows(t, h.srv) {
		if row["id"] != created.Data.ID {
			continue
		}
		if got, _ := row["tail"].(string); got != "9abc" {
			t.Errorf("tail = %q, want 9abc", got)
		}
		return
	}
	t.Fatal("the connection left the list")
}

// criterion: a custom endpoint's address is editable in place. Before this route existed the
// only way to fix a typo in a base URL was to delete the connection, which took its spend, its
// cap and its card with it.
func TestAnAddressCanBeEditedInPlace(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey

	resp := h.post(t, "/v1/providers",
		`{"provider":"custom","name":"Demo","baseUrl":"http://127.0.0.1:8341/v1","token":"zv_edit-one"}`, key)
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.Data.ID == "" {
		t.Fatal("create returned no id")
	}

	put := h.request(t, http.MethodPut, "/v1/providers/"+created.Data.ID,
		`{"baseUrl":"demo.example.com/v1"}`, key)
	put.Body.Close()
	if put.StatusCode != http.StatusOK {
		t.Fatalf("edit answered %d", put.StatusCode)
	}

	// The row says the address it was given, and the address is what a request would use.
	var found bool
	for _, row := range providerRows(t, h.srv) {
		if row["id"] != created.Data.ID {
			continue
		}
		found = true
		if got, _ := row["base_url"].(string); got != "https://demo.example.com/v1" {
			t.Errorf("base_url = %q, want the edited address with a scheme", got)
		}
	}
	if !found {
		t.Fatal("the connection left the list")
	}
}

// criterion: a subscription's address comes from its login, so editing it is refused rather
// than accepted and quietly ignored.
func TestASubscriptionAddressIsNotEditable(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", func(s *settings.Settings) {
		s.Providers = append(s.Providers, settings.Provider{
			ID: "oauth1", Name: "Claude Code", Kind: "anthropic",
			BaseURL: "https://api.anthropic.com", Auth: "oauth",
		})
	})
	key := h.store.Snapshot().GatewayKey

	put := h.request(t, http.MethodPut, "/v1/providers/oauth1",
		`{"baseUrl":"https://elsewhere.example"}`, key)
	put.Body.Close()
	if put.StatusCode != http.StatusBadRequest {
		t.Errorf("a subscription address answered %d, want 400", put.StatusCode)
	}
	for _, row := range providerRows(t, h.srv) {
		if row["id"] != "oauth1" {
			continue
		}
		if got, _ := row["base_url"].(string); got != "https://api.anthropic.com" {
			t.Errorf("base_url = %q, want the untouched address", got)
		}
		return
	}
}
