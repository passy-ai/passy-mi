package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// sendJSON is postJSON with the method the route asks for. The PATCH below renames, and a
// POST would land on the create route and mint a second connection instead.
func sendJSON(t *testing.T, srv *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set(GatewayHeader, srv.cfg.Store.Snapshot().GatewayKey)
	srv.localMutation(recorder, request)
	var out map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &out)
	return recorder.Code, out
}

// A signed-in connection is named and addressed by its owner, not by its vendor.
//
// Two Claude seats are two connections with one vendor name, so both were "Claude Code" and
// both answered to `claude`, and nothing in the panel could tell them apart or move one off
// the name the other needed. Renaming had no way in at all: the pencil only opened on a key.
func TestASignedInConnectionCanBeRenamedAndRehandled(t *testing.T) {
	store := loginStore(t)
	if err := store.Update(func(doc *settings.Settings) error {
		doc.Providers = []settings.Provider{
			{ID: "claude-1", Name: "Claude Code", Kind: "anthropic", Login: "claude-code",
				Auth: "oauth", Account: "one@example.com", Nick: "claude"},
			{ID: "claude-2", Name: "Claude Code", Kind: "anthropic", Login: "claude-code",
				Auth: "oauth", Account: "two@example.com", Nick: "claude-2"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Store: store, Keys: &loginKeys{}})

	code, payload := sendJSON(t, srv, http.MethodPatch, "/v1/providers/claude-1",
		`{"name":"Claude Work","nick":"work"}`)
	if code != http.StatusOK {
		t.Fatalf("rename a signed-in connection: status = %d: %v", code, payload)
	}

	var renamed *settings.Provider
	snapshot := store.Snapshot()
	for at := range snapshot.Providers {
		if snapshot.Providers[at].ID == "claude-1" {
			renamed = &snapshot.Providers[at]
		}
	}
	if renamed == nil {
		t.Fatal("the connection disappeared from the document")
	}
	if renamed.Name != "Claude Work" || renamed.Nick != "work" {
		t.Fatalf("stored as %q / %q, want Claude Work / work", renamed.Name, renamed.Nick)
	}
	// The handle is what the catalogue and the route both read, so the new one has to be the
	// one that answers and the old one has to stop: an id is only addressable once.
	if got := prefixOf(*renamed); got != "work" {
		t.Fatalf("models are addressed as %q, want work", got)
	}
}

func TestARenameIsRefusedWithTheRuleItBroke(t *testing.T) {
	store := loginStore(t)
	if err := store.Update(func(doc *settings.Settings) error {
		doc.Providers = []settings.Provider{
			{ID: "claude-1", Name: "Claude Code", Kind: "anthropic", Login: "claude-code",
				Auth: "oauth", Nick: "claude"},
			{ID: "codex-1", Name: "Codex", Kind: "openai", Login: "codex",
				Auth: "oauth", Nick: "codex"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Store: store, Keys: &loginKeys{}})

	cases := []struct {
		name string
		body string
		code int
		says string
	}{
		{"a space is not a handle", `{"name":"Claude Work","nick":"Claude Work"}`, http.StatusBadRequest,
			"lowercase letters"},
		{"a vendor's name is not a handle", `{"name":"Claude","nick":"openai"}`, http.StatusBadRequest,
			"vendor name"},
		{"a handle already in use", `{"name":"Mine","nick":"codex"}`, http.StatusConflict,
			"already answers to"},
	}
	for _, test := range cases {
		code, payload := sendJSON(t, srv, http.MethodPatch, "/v1/providers/claude-1", test.body)
		if code != test.code {
			t.Errorf("%s: status = %d, want %d: %v", test.name, code, test.code, payload)
		}
		message := ""
		if data, ok := payload["error"].(map[string]any); ok {
			message, _ = data["message"].(string)
		}
		if !strings.Contains(message, test.says) {
			t.Errorf("%s: said %q, want it to mention %q", test.name, message, test.says)
		}
	}
}
