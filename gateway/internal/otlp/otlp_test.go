package otlp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

func testStore(t *testing.T, endpoint string, enabled, bodies bool) *settings.Store {
	t.Helper()
	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *settings.Settings) error {
		s.Tracing = settings.Tracing{Enabled: enabled, Endpoint: endpoint, Project: "passy-bar-gateway", Bodies: bodies}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func completion() Completion {
	return Completion{
		Provider:      "openai",
		RequestModel:  "gpt-4o",
		ResponseModel: "gpt-4o-2024-08-06",
		InputTokens:   141,
		OutputTokens:  58,
		Start:         time.Now().Add(-2 * time.Second),
		End:           time.Now(),
		Status:        200,
		Input:         `{"messages":[{"role":"user","content":"hi"}]}`,
		Output:        "hello",
	}
}

func attrsOf(s Span) map[string]string {
	out := map[string]string{}
	for _, a := range s.Attrs {
		switch v := a.Val.(type) {
		case string:
			out[a.Key] = v
		case int64:
			out[a.Key] = strconv.FormatInt(v, 10)
		case []string:
			out[a.Key] = strings.Join(v, ",")
		}
	}
	return out
}

// The attribute set is the product decision: `lmnr.span.type` is what makes Laminar render a
// span, and the gen_ai pair is what fills in the model and token columns.
func TestSpanCarriesTheAttributesLaminarNeeds(t *testing.T) {
	s := BuildSpan(completion(), "trace", "span", false)
	attrs := attrsOf(s)

	for _, required := range []string{
		"lmnr.span.type", "gen_ai.request.model", "gen_ai.response.model",
		"gen_ai.provider.name", "gen_ai.operation.name",
		"gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens",
	} {
		if attrs[required] == "" {
			t.Errorf("missing required attribute %q", required)
		}
	}
	if attrs["lmnr.span.type"] != "LLM" {
		t.Errorf("lmnr.span.type = %q, want LLM", attrs["lmnr.span.type"])
	}
	if attrs["gen_ai.usage.input_tokens"] != "141" {
		t.Errorf("input tokens = %q, want 141", attrs["gen_ai.usage.input_tokens"])
	}
	if _, ok := attrs["lmnr.span.input"]; ok {
		t.Error("bodies disabled but the prompt was attached")
	}
}

func TestBodiesAttachOnlyWhenAsked(t *testing.T) {
	s := BuildSpan(completion(), "trace", "span", true)
	attrs := attrsOf(s)
	if !strings.Contains(attrs["lmnr.span.input"], "hi") {
		t.Errorf("input body missing: %q", attrs["lmnr.span.input"])
	}
	if attrs["lmnr.span.output"] != "hello" {
		t.Errorf("output body = %q", attrs["lmnr.span.output"])
	}
}

// error.type is a status code or a class name, never the provider's sentence: the message
// can contain the user's prompt.
func TestErrorTypeIsNotAMessage(t *testing.T) {
	c := completion()
	c.Status = 429
	c.ErrorType = "rate_limit_error"
	attrs := attrsOf(BuildSpan(c, "t", "s", false))
	if attrs["error.type"] != "rate_limit_error" {
		t.Errorf("error.type = %q", attrs["error.type"])
	}

	c.ErrorType = ""
	attrs = attrsOf(BuildSpan(c, "t", "s", false))
	if attrs["error.type"] != "429" {
		t.Errorf("error.type fell back to %q, want the status code", attrs["error.type"])
	}
}

func TestPayloadIsOTLPJSONWithStringInt64(t *testing.T) {
	e := New(testStore(t, "http://example.invalid", true, false), func() string { return "k" }, nil)
	body, err := e.payload(settings.Tracing{Project: "p"}, []Span{BuildSpan(completion(), "aa", "bb", false)})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	var spans []map[string]any
	rs := doc["resourceSpans"].([]any)
	for _, r := range rs {
		for _, ss := range r.(map[string]any)["scopeSpans"].([]any) {
			for _, sp := range ss.(map[string]any)["spans"].([]any) {
				spans = append(spans, sp.(map[string]any))
			}
		}
	}
	if len(spans) != 1 {
		t.Fatalf("payload has %d spans, want 1", len(spans))
	}
	if spans[0]["traceId"] != "aa" || spans[0]["spanId"] != "bb" {
		t.Errorf("ids not carried through: %v %v", spans[0]["traceId"], spans[0]["spanId"])
	}
	if _, ok := spans[0]["startTimeUnixNano"].(string); !ok {
		t.Error("timestamps must be strings: OTLP/JSON keeps 64-bit ints out of float64")
	}
}

// Disabling tracing mid-flight must drop the batch rather than send it somewhere.
func TestDisabledTracingSendsNothing(t *testing.T) {
	var hits int
	var mu sync.Mutex
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer collector.Close()

	store := testStore(t, collector.URL, false, false)
	exp := New(store, func() string { return "k" }, func(string) {})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exp.Start(ctx)

	exp.Enqueue(BuildSpan(completion(), "t", "s", false))
	time.Sleep(3 * time.Second)

	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("collector received %d requests with tracing disabled", hits)
	}
}

func TestEndpointChangeDiscardsTheBatch(t *testing.T) {
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer second.Close()

	var (
		mu        sync.Mutex
		firstHits int
		store     *settings.Store
	)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		firstHits++
		mu.Unlock()
		// The batch was built for this endpoint; while we are failing it, the user moves the
		// endpoint. The retry must notice and drop instead of posting to the old host again.
		_ = store.Update(func(s *settings.Settings) error {
			s.Tracing.Endpoint = second.URL
			return nil
		})
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer first.Close()

	store = testStore(t, first.URL, true, false)
	exp := New(store, func() string { return "k" }, func(string) {})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exp.Start(ctx)

	exp.Enqueue(BuildSpan(completion(), "t", "s", false))
	time.Sleep(2500 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if firstHits != 1 {
		t.Fatalf("old endpoint received %d attempts, want 1 (batch dropped after the change)", firstHits)
	}
}

func TestHealthURLDerivesFromEndpoint(t *testing.T) {
	got := HealthURL("https://otlp.abslm.nl/v1/traces")
	if got != "https://otlp.abslm.nl/health" {
		t.Fatalf("health URL = %q", got)
	}
}

// A collector that needs no credential is a supported target, not a misconfiguration.
// Every sink used to be gated on a project key, so a local collector or a pass-through
// endpoint that authenticates upstream received nothing at all.
func TestKeylessCollectorReceivesSpansWithoutAHeader(t *testing.T) {
	var mu sync.Mutex
	var hits int
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		sawAuth = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	exp := New(testStore(t, srv.URL+"/v1/traces", true, false), func() string { return "" },
		func(string) {})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exp.Start(ctx)
	exp.Enqueue(BuildSpan(completion(), "t", "s", false))
	time.Sleep(2500 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("keyless collector received %d posts, want 1", hits)
	}
	if sawAuth != "" {
		t.Fatalf("Authorization sent without a key: %q", sawAuth)
	}
}

var _ = os.Getenv
