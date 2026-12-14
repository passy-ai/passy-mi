package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mnfst/llm-gateway/internal/auth"
	"github.com/mnfst/llm-gateway/internal/provider"
	"github.com/mnfst/llm-gateway/internal/router"
	"github.com/mnfst/llm-gateway/internal/vault"
)

type fixture struct {
	core   *Core
	server *httptest.Server
	token  string
	key    auth.Key
}

// newFixture builds a daemon in memory with one API-key connection pointed at a stub upstream.
func newFixture(t *testing.T, ambient func(*Core)) *fixture {
	t.Helper()
	dir := t.TempDir()
	store, err := vault.Open(vault.Options{Mode: vault.ModeEncryptedFile, Dir: filepath.Join(dir, "vault")})
	if err != nil {
		t.Fatalf("vault: %v", err)
	}
	keys, err := auth.Open(filepath.Join(dir, "keys.db"))
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	t.Cleanup(func() { _ = keys.Close() })

	registry, err := provider.LoadRegistry(store)
	if err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	core := &Core{
		Dir: dir, Vault: store, Keys: keys, Providers: registry,
		Refresher: provider.NewRefresher(store), Table: router.NewTable(),
		Gate: auth.NewGate(logger), Logger: logger, Version: "test",
	}
	core.Dispatcher = router.NewDispatcher(core.Table, registry, core.Refresher)
	if ambient != nil {
		ambient(core)
	}

	token, key, err := keys.Create("test", auth.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(core.Gate.Wrap(keys, core.routes()))
	t.Cleanup(server.Close)
	return &fixture{core: core, server: server, token: token, key: key}
}

// upstream is a stub vendor. It answers with the recorded status and reports what headers it
// actually received, which is how the header-stripping claim gets checked end to end.
type upstream struct {
	*httptest.Server
	status  atomic.Int64
	headers atomic.Value // http.Header
	calls   atomic.Int64
	body    atomic.Value // []byte
}

func newUpstream(t *testing.T, status int) *upstream {
	t.Helper()
	u := &upstream{}
	u.status.Store(int64(status))
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.calls.Add(1)
		u.headers.Store(r.Header.Clone())
		payload, _ := io.ReadAll(r.Body)
		u.body.Store(payload)
		if int(u.status.Load()) != http.StatusOK {
			w.WriteHeader(int(u.status.Load()))
			_, _ = w.Write([]byte(`{"error":{"message":"vendor says no"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":12,"completion_tokens":3}}`))
	}))
	t.Cleanup(u.Close)
	return u
}

func addProvider(t *testing.T, core *Core, id, model, baseURL, credential string) {
	t.Helper()
	p := provider.Provider{
		ID: id, Name: id, Kind: provider.KindAPI, Protocol: provider.ProtocolOpenAI,
		BaseURL: baseURL, AuthStyle: provider.AuthBearer, Secret: "provider/" + id + "/credential",
		Models: []string{model}, Prices: map[string]provider.Price{model: {InputPerMTok: 1, OutputPerMTok: 3}},
	}
	if err := core.Providers.Put(p); err != nil {
		t.Fatal(err)
	}
	if err := core.Refresher.PutSecret(p, credential); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) post(t *testing.T, path, token, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// Criterion: a virtual key gets a completion, the usage is charged to that key, and the
// upstream sees the provider's credential and none of the caller's.
func TestDataPlaneServesAndCharges(t *testing.T) {
	vendor := newUpstream(t, http.StatusOK)
	f := newFixture(t, func(core *Core) { addProvider(t, core, "paid", "m", vendor.URL, "sk-upstream") })

	response := f.post(t, "/v1/chat/completions", f.token, `{"model":"m","messages":[{"role":"user","content":"Say: ok"}]}`)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("status %d: %s", response.StatusCode, body)
	}
	payload, _ := io.ReadAll(response.Body)
	if !bytes.Contains(payload, []byte(`"ok"`)) {
		t.Fatalf("body = %s", payload)
	}

	sent := vendor.headers.Load().(http.Header)
	if got := sent.Get("Authorization"); got != "Bearer sk-upstream" {
		t.Fatalf("upstream Authorization = %q", got)
	}
	if bytes.Contains(vendor.body.Load().([]byte), []byte("vk-")) {
		t.Fatal("a virtual key reached the upstream body")
	}

	usage, err := f.core.Keys.Usage(f.key.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Requests != 1 {
		t.Fatalf("requests charged = %d, want 1", usage.Requests)
	}
	if usage.Tokens != 15 {
		t.Fatalf("tokens charged = %d, want 15", usage.Tokens)
	}
	if usage.Cost <= 0 {
		t.Fatalf("cost charged = %v, want the price table's number", usage.Cost)
	}
}

// Criterion: everything that is not /v1/* is a JSON 404 — no HTML, no admin surface, nothing
// for a browser to render.
func TestThereIsNoWebSurface(t *testing.T) {
	f := newFixture(t, nil)
	for _, path := range []string{"/", "/admin", "/ui", "/index.html", "/v1", "/static/app.js"} {
		// Without a key: 401, because authentication runs before routing — an anonymous caller
		// learns nothing at all, not even which paths exist.
		request, _ := http.NewRequest(http.MethodGet, f.server.URL+path, nil)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s answered %d without a key, want 401", path, response.StatusCode)
		}
		if ct := response.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s answered Content-Type %q", path, ct)
		}
		if bytes.Contains(bytes.ToLower(body), []byte("<html")) {
			t.Fatalf("%s answered HTML", path)
		}

		// With a valid key: 404 for everything outside /v1, still JSON.
		request, _ = http.NewRequest(http.MethodGet, f.server.URL+path, nil)
		request.Header.Set("Authorization", "Bearer "+f.token)
		response, err = http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s answered %d with a key, want 404", path, response.StatusCode)
		}
		if bytes.Contains(bytes.ToLower(body), []byte("<html")) {
			t.Fatalf("%s answered HTML", path)
		}
	}
}

// Criterion: the panic switch stops traffic at the data plane, and resuming restores it.
func TestPanicSwitchStopsTheDataPlane(t *testing.T) {
	vendor := newUpstream(t, http.StatusOK)
	f := newFixture(t, func(core *Core) { addProvider(t, core, "paid", "m", vendor.URL, "k") })

	f.core.Gate.Pause()
	response := f.post(t, "/v1/chat/completions", f.token, `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("paused data plane answered %d", response.StatusCode)
	}
	if vendor.calls.Load() != 0 {
		t.Fatal("a paused request reached the vendor")
	}

	f.core.Gate.Resume()
	response = f.post(t, "/v1/chat/completions", f.token, `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("resumed data plane answered %d", response.StatusCode)
	}
}

// Criterion: a key the store never minted is refused before anything upstream, and so is a
// model outside its allowlist.
func TestAuthenticationAndAllowlist(t *testing.T) {
	vendor := newUpstream(t, http.StatusOK)
	f := newFixture(t, func(core *Core) { addProvider(t, core, "paid", "m", vendor.URL, "k") })

	response := f.post(t, "/v1/chat/completions", "", `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a keyless request answered %d", response.StatusCode)
	}

	response = f.post(t, "/v1/chat/completions", "vk-00000000-"+strings.Repeat("z", 32), `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an invented key answered %d", response.StatusCode)
	}

	allowed, allowedKey, err := f.core.Keys.Create("narrow", auth.Policy{Models: []string{"only-this"}})
	if err != nil {
		t.Fatal(err)
	}
	response = f.post(t, "/v1/chat/completions", allowed, `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("a disallowed model answered %d", response.StatusCode)
	}
	if usage, _ := f.core.Keys.Usage(allowedKey.Lookup); usage.Requests != 0 {
		t.Fatalf("a refused request was charged: %+v", usage)
	}
	if vendor.calls.Load() != 0 {
		t.Fatal("a refused request reached the vendor")
	}
}

// Criterion: when the first upstream rate-limits, the request is served by the fallback, and
// the caller sees a 200 — the chain is invisible unless it fails.
func TestFailoverOnRateLimit(t *testing.T) {
	limited := newUpstream(t, http.StatusTooManyRequests)
	healthy := newUpstream(t, http.StatusOK)

	f := newFixture(t, func(core *Core) {
		addProvider(t, core, "plan", "m", limited.URL, "plan-token")
		addProvider(t, core, "paid", "m", healthy.URL, "sk-paid")
		if err := core.Table.Set(router.Route{Alias: "m", Chain: []router.Step{
			{ProviderID: "plan"}, {ProviderID: "paid"},
		}}); err != nil {
			t.Fatal(err)
		}
	})

	response := f.post(t, "/v1/chat/completions", f.token, `{"model":"m"}`)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want the fallback's 200", response.StatusCode)
	}
	if limited.calls.Load() != 1 || healthy.calls.Load() != 1 {
		t.Fatalf("calls: limited=%d healthy=%d", limited.calls.Load(), healthy.calls.Load())
	}
	if got := healthy.headers.Load().(http.Header).Get("Authorization"); got != "Bearer sk-paid" {
		t.Fatalf("the fallback carried %q", got)
	}
}

// Criterion: a model nothing serves is a 502 that says what was tried, not a panic and not a
// 500 with a stack trace in the log.
func TestUnknownModelIsARefusal(t *testing.T) {
	f := newFixture(t, nil)
	response := f.post(t, "/v1/chat/completions", f.token, `{"model":"nobody-serves-this"}`)
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"code":"no_upstream"`)) || !bytes.Contains(body, []byte(`"attempts":[]`)) {
		t.Fatalf("body = %s", body)
	}
}

// Criterion: the control plane creates a key that works on the data plane, and the plaintext
// appears exactly once.
func TestControlPlaneCreatesAWorkingKey(t *testing.T) {
	vendor := newUpstream(t, http.StatusOK)
	f := newFixture(t, func(core *Core) { addProvider(t, core, "paid", "m", vendor.URL, "k") })

	raw, err := f.core.createKey(context.Background(), json.RawMessage(`{"name":"menu","policy":{"requests":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	created := raw.(CreatedKey)
	if !strings.HasPrefix(created.Token, "vk-") {
		t.Fatalf("created = %+v", created)
	}

	response := f.post(t, "/v1/chat/completions", created.Token, `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("a key minted over IPC did not work: %d", response.StatusCode)
	}

	// The policy came with it: two requests, then the third is refused.
	for i := 0; i < 1; i++ {
		response = f.post(t, "/v1/chat/completions", created.Token, `{"model":"m"}`)
		response.Body.Close()
	}
	response = f.post(t, "/v1/chat/completions", created.Token, `{"model":"m"}`)
	response.Body.Close()
	if response.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("the quota did not hold: %d", response.StatusCode)
	}
}
