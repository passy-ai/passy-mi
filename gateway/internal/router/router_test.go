package router

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mnfst/llm-gateway/internal/provider"
)

// fakeProviders is a registry by hand: the router only ever asks Get and List.
type fakeProviders struct {
	items map[string]provider.Provider
}

func (f *fakeProviders) Get(id string) (provider.Provider, error) {
	p, ok := f.items[id]
	if !ok {
		return provider.Provider{}, errors.New("no such provider: " + id)
	}
	return p, nil
}

func (f *fakeProviders) List() []provider.Provider {
	out := make([]provider.Provider, 0, len(f.items))
	for _, p := range f.items {
		out = append(out, p)
	}
	return out
}

// fakeTokens returns one credential per provider without touching a vault.
type fakeTokens map[string]string

func (f fakeTokens) Token(_ context.Context, p provider.Provider) (string, error) {
	token, ok := f[p.ID]
	if !ok {
		return "", errors.New("no credential for " + p.ID)
	}
	return token, nil
}

func subscription(id, model string) provider.Provider {
	return provider.Provider{
		ID: id, Name: id, Kind: provider.KindOAuth, Protocol: provider.ProtocolAnthropic,
		BaseURL: "https://upstream.invalid", AuthStyle: provider.AuthBearer, Secret: "s/" + id,
		Models: []string{model},
	}
}

func apiKey(id, model string) provider.Provider {
	return provider.Provider{
		ID: id, Name: id, Kind: provider.KindAPI, Protocol: provider.ProtocolOpenAI,
		BaseURL: "https://upstream.invalid", AuthStyle: provider.AuthXAPI, Secret: "s/" + id,
		Models: []string{model}, Prices: map[string]provider.Price{model: {InputPerMTok: 1, OutputPerMTok: 2}},
	}
}

// scripted spins up an upstream that answers with the given statuses in order, recording the
// request each time so a test can assert what was actually sent.
type scripted struct {
	*httptest.Server
	statuses []int
	bodies   []map[string]any
	headers  []http.Header
	calls    atomic.Int64
}

func newScripted(t *testing.T, statuses ...int) *scripted {
	t.Helper()
	s := &scripted{statuses: statuses}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(s.calls.Add(1)) - 1
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.bodies = append(s.bodies, body)
		s.headers = append(s.headers, r.Header.Clone())

		status := http.StatusOK
		if index < len(s.statuses) {
			status = s.statuses[index]
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"message":"upstream says no"}}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func dispatcher(t *testing.T, providers map[string]provider.Provider, tokens fakeTokens, table *Table) *Dispatcher {
	t.Helper()
	// Every provider points at its own scripted server by way of BaseURL rewriting in the tests.
	source := &fakeProviders{items: providers}
	d := NewDispatcher(table, source, tokens)
	d.Client = http.DefaultClient
	return d
}

// Criterion: a 429 on the plan falls through to the next step, and the HTTP call that made it
// is recorded. This is the case the whole chain exists for.
func TestRateLimitFallsThroughToTheAPIKey(t *testing.T) {
	quota := newScripted(t, http.StatusTooManyRequests)
	paid := newScripted(t, http.StatusOK)

	plan := subscription("claude-plan", "claude-sonnet")
	plan.BaseURL = quota.URL
	key := apiKey("openrouter", "claude-sonnet")
	key.BaseURL = paid.URL

	table := NewTable()
	if err := table.Set(Route{Alias: "claude-sonnet", Chain: []Step{
		{ProviderID: "claude-plan"},
		{ProviderID: "openrouter", Model: "anthropic/claude-sonnet"},
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := dispatcher(t, map[string]provider.Provider{"claude-plan": plan, "openrouter": key},
		fakeTokens{"claude-plan": "plan-token", "openrouter": "sk-paid"}, table).
		Do(context.Background(), Request{
			Alias: "claude-sonnet", Path: "/v1/messages",
			Body: []byte(`{"model":"claude-sonnet","max_tokens":16,"messages":[{"role":"user","content":"Say: ok"}]}`),
		})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	defer result.Response.Body.Close()

	if result.Provider.ID != "openrouter" {
		t.Fatalf("served by %q, want the API key", result.Provider.ID)
	}
	if result.Model != "anthropic/claude-sonnet" {
		t.Fatalf("model sent upstream = %q, want the mapped spelling", result.Model)
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Status != 429 || result.Attempts[1].Status != 200 {
		t.Fatalf("attempts = %+v", result.Attempts)
	}
	if paid.bodies[0]["model"] != "anthropic/claude-sonnet" {
		t.Fatalf("the second hop sent model %v", paid.bodies[0]["model"])
	}
	// The credential changes with the hop: the plan token must not follow the request to the
	// pay-per-use provider.
	if got := paid.headers[0].Get("x-api-key"); got != "sk-paid" {
		t.Fatalf("pay-per-use hop carried x-api-key %q", got)
	}
	if got := paid.headers[0].Get("Authorization"); got != "" {
		t.Fatalf("the plan token followed the request: %q", got)
	}
}

// Criterion: a caller's mistake is not retried — the second provider would charge for the same
// complaint.
func TestBadRequestStopsTheChain(t *testing.T) {
	plan := newScripted(t, http.StatusBadRequest)
	paid := newScripted(t, http.StatusOK)

	primary := subscription("plan", "model")
	primary.BaseURL = plan.URL
	backup := apiKey("paid", "model")
	backup.BaseURL = paid.URL

	table := NewTable()
	_ = table.Set(Route{Alias: "model", Chain: []Step{{ProviderID: "plan"}, {ProviderID: "paid"}}})

	result, err := dispatcher(t, map[string]provider.Provider{"plan": primary, "paid": backup},
		fakeTokens{"plan": "p", "paid": "k"}, table).
		Do(context.Background(), Request{Alias: "model", Path: "/v1/chat/completions", Body: []byte(`{"model":"model"}`)})
	if err != nil {
		t.Fatalf("a 400 must be returned to the caller, not retried: %v", err)
	}
	defer result.Response.Body.Close()

	if result.Response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", result.Response.StatusCode)
	}
	if len(result.Attempts) != 1 {
		t.Fatalf("attempts = %+v, want exactly one", result.Attempts)
	}
	if paid.calls.Load() != 0 {
		t.Fatal("the fallback was called for a malformed request")
	}
}

// Criterion: turning a connection off takes it out of the chain without deleting it, and the
// rest of the chain still serves.
func TestDisabledStepIsSkipped(t *testing.T) {
	live := newScripted(t, http.StatusOK)
	primary := subscription("off", "model")
	primary.Disabled = true
	primary.BaseURL = "https://should-not-be-called.invalid"
	backup := apiKey("live", "model")
	backup.BaseURL = live.URL

	table := NewTable()
	_ = table.Set(Route{Alias: "model", Chain: []Step{{ProviderID: "off"}, {ProviderID: "live"}}})

	result, err := dispatcher(t, map[string]provider.Provider{"off": primary, "live": backup},
		fakeTokens{"off": "x", "live": "y"}, table).
		Do(context.Background(), Request{Alias: "model", Path: "/v1/chat/completions", Body: []byte(`{"model":"model"}`)})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	defer result.Response.Body.Close()
	if result.Provider.ID != "live" {
		t.Fatalf("served by %q", result.Provider.ID)
	}
	if result.Attempts[0].ProviderID != "off" || result.Attempts[0].Err == "" {
		t.Fatalf("the disabled hop was not recorded: %+v", result.Attempts)
	}
}

// Criterion: exhausting the chain is one clear error carrying the trail, not a bare 500.
func TestExhaustedChainReportsEveryAttempt(t *testing.T) {
	first := newScripted(t, http.StatusServiceUnavailable)
	second := newScripted(t, http.StatusTooManyRequests)

	a := subscription("a", "m")
	a.BaseURL = first.URL
	b := subscription("b", "m")
	b.BaseURL = second.URL

	table := NewTable()
	_ = table.Set(Route{Alias: "m", Chain: []Step{{ProviderID: "a"}, {ProviderID: "b"}}})

	result, err := dispatcher(t, map[string]provider.Provider{"a": a, "b": b},
		fakeTokens{"a": "1", "b": "2"}, table).
		Do(context.Background(), Request{Alias: "m", Path: "/v1/messages", Body: []byte(`{"model":"m"}`)})
	if !errors.Is(err, ErrNoChain) {
		t.Fatalf("err = %v, want ErrNoChain", err)
	}
	if result.Response != nil {
		t.Fatalf("a response leaked out of an exhausted chain")
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Status != 503 || result.Attempts[1].Status != 429 {
		t.Fatalf("attempts = %+v", result.Attempts)
	}
}

// Criterion: with no route configured, an alias resolves to every enabled provider that lists
// it — so a new connection works without a routing document.
func TestUnroutedAliasUsesTheProviderList(t *testing.T) {
	server := newScripted(t, http.StatusOK)
	p := subscription("only", "sol")
	p.BaseURL = server.URL
	off := apiKey("off", "sol")
	off.Disabled = true

	result, err := dispatcher(t, map[string]provider.Provider{"only": p, "off": off},
		fakeTokens{"only": "t", "off": "u"}, NewTable()).
		Do(context.Background(), Request{Alias: "sol", Path: "/v1/messages", Body: []byte(`{"model":"sol"}`)})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	defer result.Response.Body.Close()
	if result.Provider.ID != "only" {
		t.Fatalf("served by %q", result.Provider.ID)
	}
}

// Criterion: a virtual key never leaves the process — not in Authorization, not in x-api-key,
// not in a cookie — and the upstream credential arrives exactly once.
func TestInboundCredentialIsStrippedBeforeForwarding(t *testing.T) {
	server := newScripted(t, http.StatusOK)
	p := apiKey("paid", "m")
	p.BaseURL = server.URL

	headers := http.Header{}
	headers.Set("Authorization", "Bearer vk-12345678-"+strings.Repeat("A", 32))
	headers.Set("x-api-key", "vk-12345678-"+strings.Repeat("A", 32))
	headers.Set("Cookie", "session=secret")
	headers.Set("anthropic-version", "2023-06-01")
	headers.Set("X-Passy-Request", "internal")

	table := NewTable()
	_ = table.Set(Route{Alias: "m", Chain: []Step{{ProviderID: "paid"}}})
	result, err := dispatcher(t, map[string]provider.Provider{"paid": p}, fakeTokens{"paid": "sk-real"}, table).
		Do(context.Background(), Request{Alias: "m", Path: "/v1/chat/completions", Headers: headers, Body: []byte(`{"model":"m"}`)})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	defer result.Response.Body.Close()

	sent := server.headers[0]
	if got := sent.Get("x-api-key"); got != "sk-real" {
		t.Fatalf("upstream x-api-key = %q, want the provider credential", got)
	}
	if got := sent.Get("Authorization"); got != "" {
		t.Fatalf("upstream Authorization = %q, want nothing", got)
	}
	if got := sent.Get("Cookie"); got != "" {
		t.Fatalf("the caller's cookie was forwarded: %q", got)
	}
	if got := sent.Get("X-Passy-Request"); got != "" {
		t.Fatalf("an internal header was forwarded: %q", got)
	}
	if got := sent.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("a protocol header was dropped: %q", got)
	}
}

// Criterion: the pass-through transport strips credentials too, because it is the last place
// before bytes leave the process.
func TestStripAuthTransport(t *testing.T) {
	var seen http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	request, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer vk-x")
	request.Header.Set("x-api-key", "vk-y")
	request.Header.Set("Content-Type", "application/json")

	client := &http.Client{Transport: StripAuth{Base: http.DefaultTransport}}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if seen.Get("Authorization") != "" || seen.Get("x-api-key") != "" {
		t.Fatalf("stripped transport forwarded %v", seen)
	}
}

// Criterion: model rewriting touches only the model field.
func TestWithModel(t *testing.T) {
	body := []byte(`{"model":"alias","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	out, err := WithModel(body, "claude-sonnet-4-5")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "claude-sonnet-4-5" || doc["max_tokens"].(float64) != 16 {
		t.Fatalf("rewritten body = %s", out)
	}
	notJSON := []byte("model=alias")
	if out, err := WithModel(notJSON, "x"); err != nil || string(out) != string(notJSON) {
		t.Fatalf("a non-JSON body was changed: %q %v", out, err)
	}
}

// Criterion: routes are validated at write time and returned in a stable order.
func TestTableValidationAndOrder(t *testing.T) {
	table := NewTable()
	if err := table.Set(Route{Alias: "", Chain: []Step{{ProviderID: "a"}}}); err == nil {
		t.Fatal("an empty alias was stored")
	}
	if err := table.Set(Route{Alias: "x"}); err == nil {
		t.Fatal("an empty chain was stored")
	}
	if err := table.Set(Route{Alias: "x", Chain: []Step{{ProviderID: ""}}}); err == nil {
		t.Fatal("a step without a provider was stored")
	}
	_ = table.Set(Route{Alias: "b", Chain: []Step{{ProviderID: "p"}}})
	_ = table.Set(Route{Alias: "a", Chain: []Step{{ProviderID: "p"}}})
	routes := table.Routes()
	if len(routes) != 2 || routes[0].Alias != "a" || routes[1].Alias != "b" {
		t.Fatalf("routes = %+v", routes)
	}
	if got := table.Chain("a"); len(got) != 1 || got[0].ProviderID != "p" {
		t.Fatalf("chain = %+v", got)
	}
	table.Delete("a")
	if len(table.Chain("a")) != 0 {
		t.Fatal("deleted route still resolves")
	}
}

// Criterion: the retryable set is exactly the failures worth another provider's quota.
func TestRetryable(t *testing.T) {
	for _, status := range []int{429, 402, 403, 408, 502, 503, 504} {
		if !Retryable(status) {
			t.Fatalf("%d must be retryable", status)
		}
	}
	for _, status := range []int{200, 400, 401, 404, 422} {
		if Retryable(status) {
			t.Fatalf("%d must not be retryable", status)
		}
	}
}

var _ io.Reader = strings.NewReader("")
