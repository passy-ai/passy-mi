package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/keys"
	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/otlp"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// harness starts the real gateway against a fake provider. Nothing here is a stub of the
// code under test: the listener, the auth check, the reverse proxy and the ledger are the
// same ones the app runs.
type harness struct {
	srv    *Server
	store  *settings.Store
	ledger *limits.Ledger
	base   string
	warns  atomic.Int64
	warnCh chan string
}

func newHarness(t *testing.T, upstreamURL string, tweak func(*settings.Settings)) *harness {
	t.Helper()
	// A private config directory moves both stores: the settings file and the key files. The
	// key store used to fall through to the real one, so a test that created a connection left
	// its secret in the developer's credentials directory next to the connections they use.
	t.Setenv("PASSYBAR_CONFIG_DIR", t.TempDir())
	// A private settings file keeps the test out of the developer's real one. HOME is left
	// alone on purpose: Security.framework finds the login keychain through it, so faking it
	// makes every Keychain write fail with OSStatus -60006.
	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if err := store.Update(func(s *settings.Settings) error {
		s.Providers = []settings.Provider{{
			ID: "p1", Name: "test", Kind: "openai", BaseURL: upstreamURL, KeyID: "k1",
		}}
		s.ActiveProvider = "p1"
		if tweak != nil {
			tweak(s)
		}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	h := &harness{store: store, warnCh: make(chan string, 8)}

	// No CLI login on this test machine: a credential the gateway stored is what it must use,
	// and reading the developer's real ~/.codex/auth.json would test their laptop instead.
	savedReader := readCLICredential
	readCLICredential = func(oauth.Kind) (oauth.Credential, error) { return oauth.Credential{}, oauth.ErrNotFound }
	t.Cleanup(func() { readCLICredential = savedReader })
	cliCredentials.Range(func(key, _ any) bool { cliCredentials.Delete(key); return true })

	ledger, err := limits.Open(t.TempDir() + "/usage.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	h.ledger = ledger
	t.Cleanup(func() { _ = ledger.Close() })

	// The provider credential lives in the real Keychain, as it does in the app: the proxy
	// refuses to forward without one, so a test that skipped this would be testing a
	// different program.
	keyStore := keys.New()
	if err := keyStore.Set("k1", "test-provider-secret"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = keyStore.Delete("k1") })

	h.srv = New(Config{
		Store:  store,
		Keys:   keyStore,
		Ledger: ledger,
	})
	addr, err := h.srv.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = h.srv.Close(ctx)
	})
	h.base = "http://" + addr

	// Criterion: the address actually bound is loopback and is the one reported.
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("bound address %q is not loopback", addr)
	}
	return h
}

func (h *harness) post(t *testing.T, path, body, key string) *http.Response {
	t.Helper()
	return h.request(t, http.MethodPost, path, body, key)
}

func (h *harness) request(t *testing.T, method, path, body, key string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, h.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(GatewayHeader, key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	return resp
}

func sseUpstream(t *testing.T, frames []string, gap time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, _ := w.(http.Flusher)
		for i, f := range frames {
			if i > 0 && gap > 0 {
				time.Sleep(gap)
			}
			_, _ = io.WriteString(w, f)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
}

// Criterion 2: without the gateway key, 401; with it, the request is forwarded.
func TestGatewayKeyIsRequired(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","usage":{"prompt_tokens":3,"completion_tokens":4}}`)
	}))
	defer upstream.Close()

	h := newHarness(t, upstream.URL, nil)
	key := h.store.GatewayKey()

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without a key: status %d, want 401", resp.StatusCode)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatal("an unauthenticated request reached the provider")
	}

	resp = h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, "wrong-key")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key: status %d, want 401", resp.StatusCode)
	}

	resp = h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, key)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("with the key: status %d, want 200", resp.StatusCode)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream saw %d calls, want 1", upstreamCalls.Load())
	}
}

// Cards are the credential: a card's token authenticates, the app's own gateway key still
// does, and a card routes by model within the providers it lists.
func TestCardKeyAuthenticatesAndRoutes(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	upstream := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, tag)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"x","usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}))
	}

	openai := upstream("openai")
	defer openai.Close()
	anthropic := upstream("anthropic")
	defer anthropic.Close()

	card := settings.Card{
		ID: "c1", Name: "coding agent", Token: "me_" + strings.Repeat("a", 32),
		Providers: []string{"p1", "p2"},
	}
	h := newHarness(t, openai.URL, func(s *settings.Settings) {
		s.Providers = append(s.Providers, settings.Provider{
			ID: "p2", Name: "claude", Kind: "anthropic", BaseURL: anthropic.URL, KeyID: "k2",
		})
		s.Cards = []settings.Card{card}
	})
	if err := h.srv.cfg.Keys.Set("k2", "anthropic-secret"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete("k2") })

	// The card token is a credential.
	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, card.Token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("card token: status %d, want 200", resp.StatusCode)
	}

	// A model that needs the second provider goes there, even though p1 is listed first.
	resp = h.post(t, "/v1/chat/completions", `{"model":"claude-sonnet-4-5"}`, card.Token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("claude via card: status %d, want 200", resp.StatusCode)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "openai" || seen[1] != "anthropic" {
		t.Fatalf("upstreams saw %v, want [openai anthropic]", seen)
	}
}

// A card whose providers are all gone fails loudly instead of silently using someone else's
// key: forwarding to a provider a card did not name is how a key gets spent by the wrong
// agent.
func TestCardWithNoProvidersLeftRefuses(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("an orphaned card reached the provider")
	}))
	defer upstream.Close()

	card := settings.Card{ID: "c1", Name: "orphan", Token: "me_" + strings.Repeat("b", 32),
		Providers: []string{"gone"}}
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Cards = []settings.Card{card}
	})

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, card.Token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("orphaned card: status %d, want 503", resp.StatusCode)
	}
}

// Criterion 1: chunks arrive as they are produced, not in one write at the end.
func TestStreamingIsIncremental(t *testing.T) {
	upstream := sseUpstream(t, []string{
		`data: {"model":"gpt-4o","choices":[{"delta":{"content":"one"}}]}` + "\n\n",
		`data: {"model":"gpt-4o","choices":[{"delta":{"content":"two"}}]}` + "\n\n",
		`data: {"model":"gpt-4o","choices":[{"delta":{"content":"three"}}],"usage":{"prompt_tokens":9,"completion_tokens":5}}` + "\n\n",
		"data: [DONE]\n\n",
	}, 300*time.Millisecond)
	defer upstream.Close()

	h := newHarness(t, upstream.URL, nil)
	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`, h.store.GatewayKey())
	defer resp.Body.Close()

	start := time.Now()
	var arrivals []time.Duration
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") && !strings.Contains(line, "[DONE]") {
			arrivals = append(arrivals, time.Since(start))
		}
	}
	if len(arrivals) != 3 {
		t.Fatalf("saw %d frames, want 3: %v", len(arrivals), arrivals)
	}
	// The upstream spaces frames 300ms apart. If the proxy buffered the stream, every
	// frame would land at the same instant when the upstream closed.
	if spread := arrivals[2] - arrivals[0]; spread < 450*time.Millisecond {
		t.Fatalf("frames arrived within %s of each other: the stream was buffered, not forwarded (%v)",
			spread, arrivals)
	}
	if arrivals[0] > 250*time.Millisecond {
		t.Fatalf("first frame took %s, want it forwarded as soon as it was written", arrivals[0])
	}
}

// Criterion 3: ten parallel requests against room for three cause at most ~four admissions.
func TestParallelAdmissionsAreBounded(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Hold the request open so reservations overlap, which is the whole point.
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer upstream.Close()

	const concurrency = 10
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("x", 360) + `"}]}`
	estimate := int64(len(body) / 4)

	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Limits = []settings.Limit{{
			ID: "lim", KeyID: "k1", WindowSec: 3600, CapTokens: 3 * estimate, SetAt: time.Now(),
		}}
	})

	var (
		admitted atomic.Int64
		refused  atomic.Int64
		wg       sync.WaitGroup
	)
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, h.base+"/v1/chat/completions", strings.NewReader(body))
			req.Header.Set(GatewayHeader, h.store.GatewayKey())
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			switch resp.StatusCode {
			case http.StatusOK:
				admitted.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			}
		}()
	}
	wg.Wait()

	if admitted.Load() > 4 {
		t.Fatalf("%d of %d requests were admitted against room for three: reservations are not holding",
			admitted.Load(), concurrency)
	}
	if admitted.Load() < 1 {
		t.Fatal("nothing was admitted at all: the limit refuses work that fits")
	}
	if admitted.Load()+refused.Load() != concurrency {
		t.Fatalf("admitted %d + refused %d != %d", admitted.Load(), refused.Load(), concurrency)
	}
	t.Logf("admitted %d, refused %d (cap allows 3)", admitted.Load(), refused.Load())
}

// Criterion 5, adapted: exactly one span per completion, carrying the attributes Laminar
// needs to render it, and no bodies unless they were enabled.
func TestOneCompletionProducesOneTrace(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-4o-mini","usage":{"prompt_tokens":141,"completion_tokens":58}}`)
	}))
	defer upstream.Close()

	var (
		mu        sync.Mutex
		spanCount int
		lastSpan  map[string]any
		authSeen  string
	)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authSeen = r.Header.Get("Authorization")
		var doc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&doc)
		spans := extractSpans(doc)
		mu.Lock()
		defer mu.Unlock()
		spanCount += len(spans)
		if len(spans) > 0 {
			lastSpan = spans[0]
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Tracing.Enabled = true
		s.Tracing.Endpoint = collector.URL
		s.Tracing.Bodies = false
	})
	attachExporter(t, h, "test-project-key", nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, h.store.GatewayKey())
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	waitFor(t, 6*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return spanCount > 0
	})

	mu.Lock()
	defer mu.Unlock()
	if spanCount != 1 {
		t.Fatalf("collector received %d spans for one completion, want exactly 1", spanCount)
	}
	if authSeen != "Bearer test-project-key" {
		t.Fatalf("collector auth = %q", authSeen)
	}

	attrs := attributesOf(lastSpan)
	if attrs["lmnr.span.type"] != "LLM" {
		t.Fatalf("lmnr.span.type = %v, want LLM (Laminar renders an empty span without it)", attrs["lmnr.span.type"])
	}
	if attrs["gen_ai.usage.input_tokens"] != "141" || attrs["gen_ai.usage.output_tokens"] != "58" {
		t.Fatalf("token attributes wrong: %v", attrs)
	}
	if attrs["gen_ai.response.model"] != "gpt-4o-mini" {
		t.Fatalf("response model = %v", attrs["gen_ai.response.model"])
	}
	if _, ok := attrs["lmnr.span.input"]; ok {
		t.Fatal("prompt body was exported with bodies disabled")
	}
	if _, ok := attrs["lmnr.span.output"]; ok {
		t.Fatal("completion body was exported with bodies disabled")
	}
}

func TestBodiesAreExportedOnlyWhenEnabled(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-4o","usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()

	var (
		mu       sync.Mutex
		captured map[string]string
	)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var doc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&doc)
		spans := extractSpans(doc)
		mu.Lock()
		defer mu.Unlock()
		if len(spans) > 0 {
			captured = attributesOf(spans[0])
		}
	}))
	defer collector.Close()

	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Tracing.Enabled = true
		s.Tracing.Endpoint = collector.URL
		s.Tracing.Bodies = true
	})
	attachExporter(t, h, "k", nil)

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"ping"}]}`, h.store.GatewayKey())
	resp.Body.Close()

	waitFor(t, 6*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return captured != nil
	})
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(captured["lmnr.span.input"], "ping") {
		t.Fatalf("input body missing with bodies enabled: %v", captured["lmnr.span.input"])
	}
	if captured["lmnr.span.output"] == "" {
		t.Fatal("output body missing with bodies enabled")
	}
}

// Criterion 6: an unreachable collector must not break completions, and must warn once.
func TestUnreachableCollectorDoesNotBreakRequests(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gpt-4o","usage":{"prompt_tokens":2,"completion_tokens":3}}`)
	}))
	defer upstream.Close()

	warns := make(chan string, 8)
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Tracing.Enabled = true
		s.Tracing.Endpoint = "http://127.0.0.1:1/v1/traces"
	})
	attachExporter(t, h, "k", func(msg string) {
		select {
		case warns <- msg:
		default:
		}
	})

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, h.store.GatewayKey())
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("completion failed because tracing failed: %d %s", resp.StatusCode, body)
	}

	var got []string
	deadline := time.After(12 * time.Second)
	for len(got) < 1 {
		select {
		case w := <-warns:
			got = append(got, w)
		case <-deadline:
			t.Fatalf("no warning logged for an unreachable collector: %v", got)
		}
	}
	// The batch is dropped after its attempts; no second warning for the same batch.
	select {
	case extra := <-warns:
		t.Fatalf("second warning for one batch: %q", extra)
	case <-time.After(3 * time.Second):
	}
	t.Logf("warning: %s", got[0])
}

func TestRedactRemovesEveryCredentialHeader(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer sk-live-1234")
	h.Set("X-Api-Key", "sk-other-5678")
	h.Set(GatewayHeader, "gateway-secret")
	h.Set("Content-Type", "application/json")

	clean := Redact(h)
	for _, k := range []string{"Authorization", "X-Api-Key", GatewayHeader} {
		if v := clean.Get(k); v != "[redacted]" {
			t.Errorf("%s = %q, want [redacted]", k, v)
		}
	}
	if clean.Get("Content-Type") != "application/json" {
		t.Error("redaction dropped a non-credential header")
	}
	line := redactHeaderLine(h)
	for _, secret := range []string{"sk-live-1234", "sk-other-5678", "gateway-secret"} {
		if strings.Contains(line, secret) {
			t.Errorf("log line leaked %q: %s", secret, line)
		}
	}
}

func TestJoinPathDoesNotDoubleVersionPrefix(t *testing.T) {
	cases := []struct{ base, in, want string }{
		{"/v1", "/v1/chat/completions", "/v1/chat/completions"},
		{"", "/v1/chat/completions", "/v1/chat/completions"},
		{"/v1/", "/v1/chat/completions", "/v1/chat/completions"},
		// This case used to expect the doubled form. Groq and Mistral, whose bases are shaped
		// exactly like this, both answer 404 for it and 401 (a real read of the request) for
		// the single one, so the doubled expectation was pinning a bug: every request through
		// a base ending in a version reached a URL the provider does not serve.
		{"/openai/v1", "/v1/chat/completions", "/openai/v1/chat/completions"},
		{"/inference/go/openai/v1", "/v1/chat/completions", "/inference/go/openai/v1/chat/completions"},
		{"/v1", "/models", "/v1/models"},
	}
	for _, c := range cases {
		if got := joinPath(c.base, c.in); got != c.want {
			t.Errorf("joinPath(%q,%q) = %q, want %q", c.base, c.in, got, c.want)
		}
	}
}

// --- helpers ----------------------------------------------------------------

// attachExporter wires a real exporter onto an already-running harness, so the store the
// proxy reads is the same one the exporter reads.
func attachExporter(t *testing.T, h *harness, key string, warn func(string)) {
	t.Helper()
	if warn == nil {
		warn = func(string) {}
	}
	exp := otlp.New(h.store, func() string { return key }, warn)
	h.srv.cfg.Spans = exp
	ctx, cancel := context.WithCancel(context.Background())
	exp.Start(ctx)
	t.Cleanup(cancel)
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", d)
}

func extractSpans(doc map[string]any) []map[string]any {
	var out []map[string]any
	rs, _ := doc["resourceSpans"].([]any)
	for _, r := range rs {
		scope, _ := r.(map[string]any)["scopeSpans"].([]any)
		for _, s := range scope {
			spans, _ := s.(map[string]any)["spans"].([]any)
			for _, sp := range spans {
				if m, ok := sp.(map[string]any); ok {
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func attributesOf(span map[string]any) map[string]string {
	out := map[string]string{}
	attrs, _ := span["attributes"].([]any)
	for _, a := range attrs {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		key, _ := m["key"].(string)
		val, _ := m["value"].(map[string]any)
		if key == "" || val == nil {
			continue
		}
		for _, k := range []string{"stringValue", "intValue", "doubleValue", "boolValue"} {
			if v, ok := val[k]; ok {
				out[key] = fmt.Sprint(v)
			}
		}
	}
	return out
}

// Criterion: two connections of one provider are two chances. A plan that is rate limited
// must hand the request to the second one instead of failing the caller — that is the whole
// point of connecting a second account.
func TestASecondConnectionTakesOverWhenTheFirstIsRateLimited(t *testing.T) {
	var rateLimited, answered atomic.Int64
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rateLimited.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"rate limited"}}`)
	}))
	defer limited.Close()

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","usage":{"prompt_tokens":3,"completion_tokens":4}}`)
	}))
	defer healthy.Close()

	h := newHarness(t, limited.URL, func(s *settings.Settings) {
		s.Providers = append(s.Providers, settings.Provider{
			ID: "p2", Name: "second seat", Kind: "openai", BaseURL: healthy.URL, KeyID: "k2",
		})
	})
	if err := h.srv.cfg.Keys.Set("k2", "second-provider-secret"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete("k2") })

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, h.store.GatewayKey())
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want the second connection's 200", resp.StatusCode)
	}
	if rateLimited.Load() != 1 || answered.Load() != 1 {
		t.Fatalf("attempts = %d limited / %d answered, want 1 and 1", rateLimited.Load(), answered.Load())
	}
}

// Criterion: failover is for "another seat may answer this", not for every failure. A
// malformed request is refused identically by every connection, and retrying it spends a
// second plan to learn nothing.
func TestABadRequestIsNotTriedOnASecondConnection(t *testing.T) {
	var second atomic.Int64
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"unsupported model"}}`)
	}))
	defer refusing.Close()

	unused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		_, _ = io.WriteString(w, `{"id":"x"}`)
	}))
	defer unused.Close()

	h := newHarness(t, refusing.URL, func(s *settings.Settings) {
		s.Providers = append(s.Providers, settings.Provider{
			ID: "p2", Name: "second", Kind: "openai", BaseURL: unused.URL, KeyID: "k2",
		})
	})
	if err := h.srv.cfg.Keys.Set("k2", "second-provider-secret"); err != nil {
		t.Fatalf("keychain: %v", err)
	}
	t.Cleanup(func() { _ = h.srv.cfg.Keys.Delete("k2") })

	resp := h.post(t, "/v1/chat/completions", `{"model":"gpt-4o"}`, h.store.GatewayKey())
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want the provider's 400", resp.StatusCode)
	}
	if second.Load() != 0 {
		t.Fatalf("the second connection was tried %d times for a bad request", second.Load())
	}
}
