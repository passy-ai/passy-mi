package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mnfst/llm-gateway/internal/quota"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: a client whose credential reads a plan has no model address, and saving it must
// not be refused for the address it does not have. Five rows could not be added at all.
func TestLimitsOnlyKindsSaveWithoutAnAddress(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})

	for index, kind := range []string{"cursor", "cline", "kiro", "trae", "warp", "devin", "iflow"} {
		field := "provider"
		if index == 0 {
			// Both spellings the panel has used: `provider` is the slug a row posts, `kind` is
			// the same value under the name the handler also reads.
			field = "kind"
		}
		body, err := json.Marshal(map[string]string{field: kind, "token": "token-" + kind})
		if err != nil {
			t.Fatal(err)
		}
		code, payload := postJSON(t, srv, srv.createProvider, "/v1/providers", string(body))
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d: %v", kind, code, payload)
		}

		var stored *settings.Provider
		snapshot := srv.cfg.Store.Snapshot()
		for at := range snapshot.Providers {
			if snapshot.Providers[at].Kind == kind {
				stored = &snapshot.Providers[at]
			}
		}
		if stored == nil {
			t.Fatalf("%s: nothing was saved", kind)
		}
		if !stored.LimitsOnly {
			t.Errorf("%s: LimitsOnly = false, want true", kind)
		}
		if stored.BaseURL != "" {
			t.Errorf("%s: BaseURL = %q, want empty", kind, stored.BaseURL)
		}
		if secret, err := srv.cfg.Keys.Get(stored.KeyID); err != nil || secret != "token-"+kind {
			t.Errorf("%s: stored secret = %q, %v", kind, secret, err)
		}
	}
}

// Criterion: every other kind keeps today's refusal exactly. A row that cannot route and has
// no address is a broken connection, not a limits-only one.
func TestOtherKindsStillNeedABaseURL(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})

	for _, body := range []string{
		`{"provider":"custom","token":"x"}`,
		`{"provider":"acme","token":"x"}`,
		`{"kind":"acme","token":"x"}`,
	} {
		code, payload := postJSON(t, srv, srv.createProvider, "/v1/providers", body)
		if code != http.StatusBadRequest {
			t.Errorf("%s -> %d %v, want 400", body, code, payload)
			continue
		}
		message, _ := payload["error"].(map[string]any)
		if got, _ := message["message"].(string); got != "a custom provider needs a base URL" {
			t.Errorf("%s -> %q, want the base URL refusal", body, got)
		}
	}
	if providers := srv.cfg.Store.Snapshot().Providers; len(providers) != 0 {
		t.Errorf("refused attempts stored %d connections", len(providers))
	}
}

// Criterion: a request that names a limits-only connection is refused, and nothing leaves the
// machine. The first connection is given a real address on purpose: the flag, not the empty
// string, is what must keep a model call away from it — otherwise a row saved before the flag
// existed would still be dialled.
func TestLimitsOnlyConnectionIsNeverRoutedTo(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Providers = append(s.Providers,
			settings.Provider{
				ID: "lim-cursor", Name: "cursor", Kind: "cursor",
				BaseURL: upstream.URL, KeyID: "k2", LimitsOnly: true,
			},
			settings.Provider{
				ID: "lim-cline", Name: "cline", Kind: "cline",
				BaseURL: "", KeyID: "k3", LimitsOnly: true,
			},
		)
	})
	if err := h.srv.cfg.Keys.Set("k2", "cursor-token"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete("k2") })
	if err := h.srv.cfg.Keys.Set("k3", "cline-token"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete("k3") })

	resp := h.post(t, "/v1/chat/completions", `{"model":"cursor/gpt-4o"}`, h.store.GatewayKey())
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "no connection named cursor serves gpt-4o") {
		t.Fatalf("body = %s", body)
	}
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("the provider saw %d calls, want 0", got)
	}

	// The same refusal when the flag is the only thing standing between the request and an
	// empty address.
	resp = h.post(t, "/v1/chat/completions", `{"model":"cline/claude-sonnet-4-5"}`, h.store.GatewayKey())
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", resp.StatusCode, body)
	}
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("the provider saw %d calls, want 0", got)
	}

	// The model list is the other half of routing: it is what an agent reads before calling.
	// A limits-only connection has no address to ask, so it must not be in that scope either.
	for _, provider := range providersFor(h.store.Snapshot(), settings.Card{}) {
		if provider.LimitsOnly {
			t.Errorf("the catalogue scope includes the limits-only connection %q", provider.Name)
		}
	}
}

// readAll drains a response body, since the harness hands back the live response.
func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(body)
}

// Criterion: a plan reader uses the token stored on this app's connection, not a login the
// other tool happens to have in the shared pool.
func TestClientPlanReaderUsesTheStoredToken(t *testing.T) {
	var gotAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"plan_usage":{"included_requests":100,"remaining_requests":40}}`))
	}))
	defer upstream.Close()

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	code, payload := postJSON(t, srv, srv.createProvider, "/v1/providers",
		`{"provider":"cursor","token":"cursor-token"}`)
	if code != http.StatusOK {
		t.Fatalf("add cursor: %d %v", code, payload)
	}

	var cursor *quota.CursorReader
	for _, entry := range srv.planReadersFor() {
		if entry.name == "cursor" {
			cursor, _ = entry.reader.(*quota.CursorReader)
		}
	}
	if cursor == nil {
		t.Fatal("the plan readers have no cursor reader")
	}
	cursor.Base = upstream.URL
	if _, err := cursor.Windows(); err != nil {
		t.Fatalf("read the plan: %v", err)
	}
	if got, _ := gotAuth.Load().(string); got != "Bearer cursor-token" {
		t.Fatalf("Authorization = %q, want the stored connection token", got)
	}
}
