package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// Criterion: a pasted setup token becomes a Claude connection, and the credential that was
// stored says it is one — so the refresh path can leave it alone instead of failing the
// next request with "no refresh token".
func TestSetupTokenBecomesAClaudeConnection(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})

	code, payload := postJSON(t, srv, srv.setupToken, "/v1/providers/oauth/setup",
		`{"provider":"claude","token":"sk-ant-oat01-pasted"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d: %v", code, payload)
	}
	data, _ := payload["data"].(map[string]any)
	id, _ := data["id"].(string)
	if id == "" {
		t.Fatalf("no connection id in %v", payload)
	}

	document := srv.cfg.Store.Snapshot()
	var stored *oauth.Credential
	for _, provider := range document.Providers {
		if provider.ID != id {
			continue
		}
		if provider.Login != string(oauth.ClaudeCode) || provider.Auth != "oauth" {
			t.Errorf("provider = %+v, want a Claude subscription", provider)
		}
		raw, err := srv.readSubscription(provider.KeyID)
		if err != nil {
			t.Fatalf("read the stored credential: %v", err)
		}
		var credential oauth.Credential
		if err := json.Unmarshal([]byte(raw), &credential); err != nil {
			t.Fatalf("credential body: %v", err)
		}
		stored = &credential
	}
	if stored == nil {
		t.Fatal("the connection was saved with no credential")
	}
	if !stored.IsSetupToken() {
		t.Errorf("mode = %q, want setup-token", stored.Mode)
	}
	if stored.Access != "sk-ant-oat01-pasted" {
		t.Errorf("access = %q", stored.Access)
	}
}

// TestSetupTokenRefusesSomethingElse: the panel's field takes a token, and a pasted API key
// has to be refused at the door rather than stored as a subscription that never works.
func TestSetupTokenRefusesSomethingElse(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})

	for _, body := range []string{
		`{"provider":"claude","token":""}`,
		`{"provider":"claude","token":"sk-ant-api03-console-key"}`,
		`{"provider":"codex","token":"sk-ant-oat01-pasted"}`,
	} {
		code, payload := postJSON(t, srv, srv.setupToken, "/v1/providers/oauth/setup", body)
		if code != http.StatusBadRequest {
			t.Errorf("%s -> %d %v, want 400", body, code, payload)
		}
	}
	if providers := srv.cfg.Store.Snapshot().Providers; len(providers) != 0 {
		t.Errorf("refused attempts stored %d connections", len(providers))
	}
}

// TestProvidersSayWhenAKeyIsUnreadable: a connection whose secret is gone must not list
// itself as a working one. It did, and the first request was where a person found out.
func TestProvidersSayWhenAKeyIsUnreadable(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})

	code, payload := postJSON(t, srv, srv.setupToken, "/v1/providers/oauth/setup",
		`{"provider":"claude","token":"sk-ant-oat01-here"}`)
	if code != http.StatusOK {
		t.Fatalf("setup: %d %v", code, payload)
	}

	// A subscription whose bundle is on disk reads as ok.
	rows := providerRows(t, srv)
	if len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
	if rows[0]["key_state"] != "ok" {
		t.Errorf("key_state = %v, want ok", rows[0]["key_state"])
	}

	// Its bundle removed is the missing case: the file is the credential.
	var keyID string
	for _, provider := range srv.cfg.Store.Snapshot().Providers {
		keyID = provider.KeyID
	}
	if err := os.Remove(srv.credentialPath(keyID)); err != nil {
		t.Fatalf("remove the bundle: %v", err)
	}
	if state := providerRows(t, srv)[0]["key_state"]; state != "missing" {
		t.Errorf("key_state = %v, want missing", state)
	}
}

// providerRows reads the panel's own list out of the handler.
func providerRows(t *testing.T, srv *Server) []map[string]any {
	t.Helper()
	recorder := httptest.NewRecorder()
	srv.providers(recorder, httptest.NewRequest(http.MethodGet, "/v1/providers", nil))
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("list body: %v (%s)", err, recorder.Body.String())
	}
	return body.Data
}
