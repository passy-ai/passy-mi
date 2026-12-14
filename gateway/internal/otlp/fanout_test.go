package otlp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// collector records what it was sent, so a test can ask the only question that matters:
// did the spans land where the person said they should.
type collector struct {
	mu   sync.Mutex
	got  []map[string]any
	auth string
}

func (c *collector) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.auth = r.Header.Get("Authorization")
		c.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []map[string]any `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		_ = json.Unmarshal(body, &doc)
		c.mu.Lock()
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				c.got = append(c.got, ss.Spans...)
			}
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *collector) spans() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]any(nil), c.got...)
}

func spanWithCard(cardID string) Span {
	c := completion()
	c.CardID = cardID
	c.CardName = cardID
	traceID, spanID := NewIDs()
	return BuildSpan(c, traceID, spanID, false)
}

// Criterion: a card's traces go to the sinks that name it, and to the sinks that name no
// card at all — which is how "keep my own copy and share it with work" works in one pass.
func TestSpansFanOutPerSinkByCard(t *testing.T) {
	personal := &collector{}
	work := &collector{}
	personalSrv := personal.server(t)
	workSrv := work.server(t)

	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *settings.Settings) error {
		s.Tracing = s.Tracing.WithSinks([]settings.Sink{
			{ID: "mine", Name: "Mine", Endpoint: personalSrv.URL, Project: "mine", Enabled: true},
			{ID: "work", Name: "Work", Endpoint: workSrv.URL, Project: "work", Enabled: true, Cards: []string{"work-card"}},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	exp := New(store, func() string { return "lmnr-key" }, func(string) {})
	exp.deliver(context.Background(), []Span{spanWithCard("work-card"), spanWithCard("personal-card")})

	if got := len(personal.spans()); got != 2 {
		t.Fatalf("personal spans = %d, want 2", got)
	}
	if got := len(work.spans()); got != 1 {
		t.Fatalf("work spans = %d, want 1 (the work card only)", got)
	}
	if personal.auth != "Bearer lmnr-key" || work.auth != "Bearer lmnr-key" {
		t.Fatalf("auth = %q / %q: one key serves every sink", personal.auth, work.auth)
	}
}

// Criterion: a disabled sink receives nothing, and the other one still does. Turning one
// collector off must not stop the other.
func TestADisabledSinkIsSkippedAndTheOtherStillReceives(t *testing.T) {
	live := &collector{}
	liveSrv := live.server(t)

	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *settings.Settings) error {
		s.Tracing = s.Tracing.WithSinks([]settings.Sink{
			{ID: "live", Name: "Live", Endpoint: liveSrv.URL, Project: "live", Enabled: true},
			{ID: "off", Name: "Off", Endpoint: "http://127.0.0.1:1/v1/traces", Project: "off", Enabled: false},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sent, _, _ := func() (int, int, int) {
		exp := New(store, func() string { return "key" }, func(string) {})
		exp.deliver(context.Background(), []Span{spanWithCard("any")})
		return exp.Stats()
	}()

	if got := len(live.spans()); got != 1 {
		t.Fatalf("live spans = %d, want 1", got)
	}
	if sent != 1 {
		t.Fatalf("sent = %d, want 1", sent)
	}
}

// Criterion: a document written before sinks existed keeps exporting. The single endpoint
// becomes one sink rather than an empty list with a target nobody reads.
func TestAnOlderDocumentKeepsExportingThroughOneSink(t *testing.T) {
	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *settings.Settings) error {
		s.Tracing = settings.Tracing{Enabled: true, Endpoint: "https://lm.example/v1/traces", Project: "old"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sinks := store.Snapshot().Tracing.EffectiveSinks()
	if len(sinks) != 1 {
		t.Fatalf("sinks = %+v", sinks)
	}
	if sinks[0].Endpoint != "https://lm.example/v1/traces" || !sinks[0].Enabled {
		t.Fatalf("sink = %+v", sinks[0])
	}
}
