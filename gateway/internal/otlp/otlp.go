// Package otlp exports one span per completion to Laminar as OTLP/HTTP+JSON.
//
// Two things matter more than the transport:
//
//  1. The attributes decide whether a trace is useful. Laminar renders a span as an LLM or
//     tool call only when it knows `lmnr.span.type`; a generic OTel span arrives, is
//     queryable, and renders empty — which reads as "the integration is broken". Generic
//     exporters (magpie's otel plugin among them) emit the `gen_ai.*` set and nothing else.
//  2. Tracing must never fail a user's request. Export happens in a background goroutine,
//     with a size cap, three attempts and a silent drop. The proxy never waits for it.
//
// Payloads are built from an allowlist, not filtered afterwards: an attribute this file
// does not name is never written, so prompt text, account names and raw errors cannot leak
// by being forgotten about.
package otlp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// Span names. One operation, one name: the model belongs in an attribute.
const (
	SpanNameLLM  = "llm.chat"
	SpanNameTool = "tool"
)

// Span types are Laminar's vocabulary, not ours, and they are case-sensitive: a span whose
// `lmnr.span.type` is anything but "LLM" or "TOOL" arrives and renders empty. This is the
// single most important attribute in the payload.
const (
	SpanTypeLLM  = "LLM"
	SpanTypeTool = "TOOL"
)

const (
	maxSpansPerBatch = 64
	maxBatchBytes    = 3 << 20 // stays under the collector's body limit
	queueDepth       = 256
	attempts         = 3
)

// Span is the subset of OpenTelemetry's span model this app uses.
type Span struct {
	TraceID string
	SpanID  string
	// ParentSpanID joins this span to the agent's own span when the agent sent a W3C
	// traceparent, so an MCP tool call the agent recorded and the completion it caused appear
	// in one trace instead of two.
	ParentSpanID string
	Name         string
	Start        time.Time
	End          time.Time
	Status       int
	ErrorType    string
	// CardID is which card made the request. It is not an attribute of its own — the payload
	// already carries passy.card.id — but the exporter reads it to decide which sinks this
	// span belongs to, and a map lookup in the hot path is cheaper than parsing attributes.
	CardID string
	Attrs  []Attr
}

// Attr is one attribute value. Only the four types OTLP/JSON supports are representable.
type Attr struct {
	Key string
	Val any // string, int64, float64, bool
}

// Completion is everything the proxy knows about one finished call.
type Completion struct {
	// Provider is the vendor slug ("custom", "anthropic"): what generic trace viewers and
	// this product's provider marks are keyed by.
	Provider string
	// ProviderName and ProviderID name the connection, not the vendor. Two custom endpoints
	// (a personal gateway and an OpenCode Go plan) are the same slug and different
	// connections, so a trace that carries only the slug cannot say which one served it.
	ProviderName string
	ProviderID   string
	// CardName is the virtual key the request was made with. Cards are how several agents
	// share one gateway, so this is the only field that says *which* agent spent the money
	// — a trace without it names a model and nothing else.
	CardName      string
	CardID        string
	RequestModel  string
	ResponseModel string
	InputTokens   int64
	OutputTokens  int64
	// Cache reads and writes are separate counters on every provider that has a cache,
	// and a span that omits them can only explain a cheap request as a short one.
	CacheRead   int64
	CacheCreate int64
	Start       time.Time
	End         time.Time
	Status      int
	Streamed    bool
	// Input and Output are set only when the user has explicitly enabled bodies.
	Input  any
	Output any
	// ErrorType is a status code or class name. Never a provider's message.
	ErrorType string
}

// NewIDs returns a fresh trace id (16 bytes) and span id (8 bytes) as lowercase hex, which
// is what OTLP/JSON expects.
func NewIDs() (traceID, spanID string) {
	t := make([]byte, 16)
	s := make([]byte, 8)
	_, _ = rand.Read(t)
	_, _ = rand.Read(s)
	return hex.EncodeToString(t), hex.EncodeToString(s)
}

// BuildSpan turns a completion into a span, using the allowlist.
//
// `lmnr.span.input` and `lmnr.span.output` are written only when the caller passes bodies,
// which it does only when the user turned bodies on. Everything else is metadata.
func BuildSpan(c Completion, traceID, spanID string, bodies bool) Span {
	if traceID == "" || spanID == "" {
		traceID, spanID = NewIDs()
	}
	return buildSpan(c, traceID, spanID, "", bodies)
}

// BuildChildSpan is BuildSpan for a request that arrived with a W3C traceparent: same trace as
// the caller, parented to the span it named, so the agent's MCP tool call and the completion it
// caused are one trace.
func BuildChildSpan(c Completion, traceID, spanID, parentID string, bodies bool) Span {
	span := buildSpan(c, traceID, spanID, "", bodies)
	span.ParentSpanID = parentID
	return span
}

func buildSpan(c Completion, traceID, spanID, parentID string, bodies bool) Span {
	model := c.ResponseModel
	if model == "" {
		model = c.RequestModel
	}

	attrs := []Attr{
		// Required first: without this Laminar renders an empty row.
		{Key: "lmnr.span.type", Val: SpanTypeLLM},
		{Key: "lmnr.span.instrumentation_source", Val: "passy-bar-gateway"},
		{Key: "lmnr.span.path", Val: []string{SpanNameLLM}},
		{Key: "lmnr.span.ids_path", Val: []string{spanID}},
		{Key: "gen_ai.operation.name", Val: "chat"},
		{Key: "gen_ai.request.model", Val: c.RequestModel},
		{Key: "gen_ai.response.model", Val: model},
		{Key: "gen_ai.provider.name", Val: c.Provider},
		{Key: "gen_ai.usage.input_tokens", Val: c.InputTokens},
		{Key: "gen_ai.usage.output_tokens", Val: c.OutputTokens},
		{Key: "gen_ai.usage.total_tokens", Val: c.InputTokens + c.OutputTokens},
	}

	if c.CacheRead > 0 || c.CacheCreate > 0 {
		// OpenTelemetry's semantic conventions name these two; a viewer that understands
		// them draws the cache split without knowing anything about this product.
		attrs = append(attrs,
			Attr{Key: "gen_ai.usage.cache_read_input_tokens", Val: c.CacheRead},
			Attr{Key: "gen_ai.usage.cache_creation_input_tokens", Val: c.CacheCreate},
		)
	}

	if c.ProviderName != "" {
		attrs = append(attrs, Attr{Key: "passy.provider.name", Val: c.ProviderName})
	}
	if c.ProviderID != "" {
		attrs = append(attrs, Attr{Key: "passy.provider.id", Val: c.ProviderID})
	}

	if c.CardName != "" {
		attrs = append(attrs, Attr{Key: "passy.card.name", Val: c.CardName})
		if c.CardID != "" {
			attrs = append(attrs, Attr{Key: "passy.card.id", Val: c.CardID})
		}
	}

	if bodies {
		if c.Input != nil {
			attrs = append(attrs, Attr{Key: "lmnr.span.input", Val: c.Input})
		}
		if c.Output != nil {
			attrs = append(attrs, Attr{Key: "lmnr.span.output", Val: c.Output})
		}
	}

	if c.Status >= 400 {
		// A status code or a class name, never the provider's sentence about it.
		kind := c.ErrorType
		if kind == "" {
			kind = strconv.Itoa(c.Status)
		}
		attrs = append(attrs, Attr{Key: "error.type", Val: kind})
	}

	return Span{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: parentID,
		Name:         SpanNameLLM,
		Start:        c.Start,
		End:          c.End,
		Status:       c.Status,
		ErrorType:    c.ErrorType,
		CardID:       c.CardID,
		Attrs:        attrs,
	}
}

// HealthURL is derived from the trace endpoint's host: the collector answers /health.
func HealthURL(endpoint string) string {
	e := strings.TrimSuffix(endpoint, "/")
	if i := strings.Index(e, "/v1/"); i > 0 {
		e = e[:i]
	}
	return e + "/health"
}

// Exporter batches spans and ships them in the background.
type Exporter struct {
	store *settings.Store
	// key is resolved at send time, so the collector credential is never held in this
	// struct longer than one attempt and never written to disk by us.
	key func() string
	// sinkKey resolves the credential for one collector. The one-key spelling above is the
	// original single target; a panel with several collectors needs a key per sink, and an
	// endpoint on this machine needs none.
	sinkKey func(settings.Sink) string
	client  *http.Client
	queue   chan Span
	warn    func(string)
	// log is the local copy of what was exported. Set after construction because the path
	// depends on the config directory, which only main knows.
	log *Log

	mu   sync.Mutex
	sent int
	fail int
	drop int
	// refused is the endpoints that answered "no". A refusal is a state, not an event: the
	// collector says the same thing to every batch, and warning each time filled the log with
	// one fact repeated every thirty seconds.
	refused map[string]bool
}

// New returns an exporter whose config is read from the store on every attempt.
func New(store *settings.Store, key func() string, warn func(string)) *Exporter {
	if warn == nil {
		warn = func(string) {}
	}
	return &Exporter{
		store: store,
		key:   key,
		sinkKey: func(settings.Sink) string {
			if key == nil {
				return ""
			}
			return key()
		},
		warn: warn,
		client: &http.Client{
			// An export is not worth an unbounded wait, and the response is a small ack.
			Timeout: 10 * time.Second,
		},
		queue: make(chan Span, queueDepth),
	}
}

// SetLog gives the exporter somewhere to keep its own copy of every span. Without one the
// export still works; the history is simply whatever the collector kept.
func (e *Exporter) SetLog(log *Log) { e.log = log }

// LocalLog is the span history, for the panel to show where it lives.
func (e *Exporter) LocalLog() *Log { return e.log }

// SetSinkKey gives the exporter a way to look up one collector's credential. Sinks without
// one are sent unauthenticated, which is what a local collector expects.
func (e *Exporter) SetSinkKey(lookup func(settings.Sink) string) {
	if lookup != nil {
		e.sinkKey = lookup
	}
}

// Enqueue never blocks and never fails the caller: if the queue is full, the span is
// dropped and the drop is counted. Losing a trace is always better than slowing a request.
func (e *Exporter) Enqueue(s Span) {
	select {
	case e.queue <- s:
	default:
		e.mu.Lock()
		e.drop++
		e.mu.Unlock()
	}
}

// Start runs the delivery loop until ctx is done.
func (e *Exporter) Start(ctx context.Context) {
	go func() {
		batch := make([]Span, 0, maxSpansPerBatch)
		var size int

		flush := func() {
			if len(batch) == 0 {
				return
			}
			out := append([]Span(nil), batch...)
			batch = batch[:0]
			size = 0
			e.deliver(ctx, out)
		}

		// A short timer, so a low-traffic app does not hold one span for long.
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				flush()
				return
			case <-ticker.C:
				flush()
			case s := <-e.queue:
				batch = append(batch, s)
				size += approximateSize(s)
				if len(batch) >= maxSpansPerBatch || size >= maxBatchBytes {
					flush()
				}
			}
		}
	}()
}

// Stats reports delivery counts for the tray's diagnostics.
func (e *Exporter) Stats() (sent, failed, dropped int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sent, e.fail, e.drop
}

func (e *Exporter) deliver(ctx context.Context, spans []Span) {
	// Fan-out, decided per span rather than per batch: one batch can hold two cards that
	// go to different collectors, and sending the whole batch to each would leak the
	// work card's traffic into the personal collector.
	// Keep the local copy before deciding where else it goes: a span that only reaches a
	// collector is a span whose history belongs to somebody else.
	cfg := e.store.TracingConfig()
	// The switch is about collecting at all, not only about exporting: a person who turned
	// tracing off does not expect the panel to keep a record of every prompt's traffic
	// either. Nothing is written and nothing is sent.
	if !cfg.Enabled {
		return
	}
	e.log.Append(spans)
	pending := map[string][]Span{}
	sinks := map[string]settings.Sink{}
	for _, span := range spans {
		for _, sink := range cfg.SinksForCard(span.CardID) {
			pending[sink.ID] = append(pending[sink.ID], span)
			sinks[sink.ID] = sink
		}
	}
	if len(pending) == 0 {
		// Nothing is configured for this traffic. Say it once per batch, not per attempt:
		// a person who has not set up a collector does not need a line per request.
		if len(cfg.SinksForCard("")) == 0 {
			e.warn("trace export skipped: no collector is enabled")
		}
		e.recordFail()
		return
	}

	// The credential is optional. A collector on this Mac, and a pass-through endpoint that
	// authenticates upstream itself, both take a bare OTLP POST; demanding a key for every
	// sink meant those endpoints received nothing and the only trace of the failure was a
	// line in a log nobody opens. The header is set when there is a key, and omitted when
	// there is not.
	key := ""
	if e.key != nil {
		key = strings.TrimSpace(e.key())
	}

	delivered := 0
	for id, batch := range pending {
		if e.deliverTo(ctx, sinks[id], key, batch) {
			delivered += len(batch)
		}
	}
	e.mu.Lock()
	if delivered > 0 {
		e.sent += delivered
	}
	e.mu.Unlock()
}

// deliverTo ships one sink's batch, retrying the way a single-sink export used to: a
// collector that is briefly down must not cost the spans it was going to receive.
func (e *Exporter) deliverTo(ctx context.Context, sink settings.Sink, fallbackKey string, spans []Span) bool {
	key := fallbackKey
	if e.sinkKey != nil {
		if own := strings.TrimSpace(e.sinkKey(sink)); own != "" {
			key = own
		}
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		// Re-read on every attempt: disabling this sink, or moving its endpoint, has to
		// affect the batch already in hand rather than the next launch.
		live := e.store.TracingConfig()
		current, ok := live.Sink(sink.ID)
		if !ok || !current.Enabled || current.Endpoint == "" {
			return false
		}

		err := e.post(ctx, settings.Tracing{
			Enabled:  true,
			Endpoint: current.Endpoint,
			Project:  current.Project,
			Bodies:   live.Bodies,
		}, current.Header, key, spans)
		if err == nil {
			e.forgetRefusal(current.Endpoint)
			return true
		}
		var refusal *StatusError
		if errors.As(err, &refusal) && refusal.Refused() {
			// The collector read the request and said no. Asking twice more changes nothing,
			// and the endpoint will say the same thing to the next batch.
			e.recordFail()
			e.refuseOnce(current.Endpoint, current.Project, err)
			return false
		}
		if attempt == attempts {
			e.recordFail()
			e.warn(fmt.Sprintf("trace export failed after %d attempts (%s): %v", attempts, current.Project, err))
			return false
		}
		backoff(ctx, attempt)
	}
	return false
}

// refuseOnce reports a collector's refusal once per endpoint, until it accepts something.
func (e *Exporter) refuseOnce(endpoint, project string, err error) {
	e.mu.Lock()
	if e.refused == nil {
		e.refused = map[string]bool{}
	}
	said := e.refused[endpoint]
	e.refused[endpoint] = true
	e.mu.Unlock()
	if said {
		return
	}
	e.warn(fmt.Sprintf(
		"trace export refused by %s (%s): %v. This endpoint wants a credential, or forwarding needs turning off.",
		endpoint, project, err,
	))
}

// forgetRefusal lets a recovered endpoint report the next refusal as news.
func (e *Exporter) forgetRefusal(endpoint string) {
	e.mu.Lock()
	delete(e.refused, endpoint)
	e.mu.Unlock()
}

func (e *Exporter) recordFail() {
	e.mu.Lock()
	e.fail++
	e.mu.Unlock()
}

func backoff(ctx context.Context, attempt int) {
	d := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// ForwardRaw sends an OTLP/JSON payload from somewhere else to one collector, unchanged.
//
// It exists because an agent's own tracing exporter already speaks this format: opencode, pi and
// anything built on an OpenTelemetry SDK POST the same document. Parsing it into our model and
// rebuilding it would drop every attribute we do not name, so it is forwarded byte for byte.
func (e *Exporter) ForwardRaw(ctx context.Context, cfg settings.Tracing, header, key string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		switch header {
		case "basic":
			req.Header.Set("Authorization", "Basic "+key)
		case "x-api-key":
			req.Header.Set("x-api-key", key)
		default:
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	req.Header.Set("User-Agent", "passybar/"+ServiceVersion)
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return &StatusError{Code: resp.StatusCode}
	}
	return nil
}

func (e *Exporter) post(ctx context.Context, cfg settings.Tracing, header, key string, spans []Span) error {
	body, err := e.payload(cfg, spans)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// Only when there is one: `Bearer ` with nothing after it is rejected by strict
	// collectors, and a keyless endpoint is a supported target.
	if key != "" {
		switch header {
		case "basic":
			req.Header.Set("Authorization", "Basic "+key)
		case "x-api-key":
			req.Header.Set("x-api-key", key)
		default:
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	req.Header.Set("User-Agent", "passybar/"+ServiceVersion)

	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return &StatusError{Code: resp.StatusCode}
	}
	return nil
}

// StatusError is a collector's own answer, as opposed to a network that never carried the
// request. The difference decides whether asking again can help.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("collector returned %d", e.Code) }

// Refused reports whether this endpoint said no rather than failed. Retrying a 401 buys three
// identical answers and a log line every batch, which is how an endpoint with no key filled
// the log with "collector returned 401" every thirty seconds.
func (e *StatusError) Refused() bool {
	switch e.Code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

// SendProbe delivers one synthetic span to a sink. It is how the panel proves an endpoint
// and a key are right before a real request depends on them.
func (e *Exporter) SendProbe(ctx context.Context, sink settings.Sink, key string) error {
	now := time.Now()
	traceID, spanID := NewIDs()
	span := BuildSpan(Completion{
		Provider:      "passy-bar",
		RequestModel:  "probe",
		ResponseModel: "probe",
		Start:         now,
		End:           now,
		Status:        200,
	}, traceID, spanID, false)
	return e.post(ctx, settings.Tracing{
		Enabled:  true,
		Endpoint: sink.Endpoint,
		Project:  sink.Project,
	}, sink.Header, key, []Span{span})
}

// ServiceVersion is stamped into the span's scope. Set by main at build time.
var ServiceVersion = "0.1.0"

// payload builds the OTLP/JSON document. It is a separate function so tests can assert the
// exact attribute set without a network.
func (e *Exporter) payload(cfg settings.Tracing, spans []Span) ([]byte, error) {
	out := make([]map[string]any, 0, len(spans))
	for _, s := range spans {
		attrs := make([]map[string]any, 0, len(s.Attrs))
		for _, a := range s.Attrs {
			v, ok := encodeValue(a.Val)
			if !ok {
				continue // an unrepresentable value is dropped, never stringified blindly
			}
			attrs = append(attrs, map[string]any{"key": a.Key, "value": v})
		}

		status := map[string]any{"code": 1} // STATUS_CODE_OK
		if s.Status >= 400 {
			status = map[string]any{"code": 2} // STATUS_CODE_ERROR
		}

		span := map[string]any{
			"traceId":           s.TraceID,
			"spanId":            s.SpanID,
			"name":              s.Name,
			"kind":              3, // SPAN_KIND_CLIENT
			"startTimeUnixNano": strconv.FormatInt(s.Start.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(s.End.UnixNano(), 10),
			"attributes":        attrs,
			"status":            status,
		}
		if s.ParentSpanID != "" {
			span["parentSpanId"] = s.ParentSpanID
		}
		out = append(out, span)
	}

	doc := map[string]any{
		"resourceSpans": []map[string]any{{
			"resource": map[string]any{
				"attributes": []map[string]any{
					{"key": "service.name", "value": map[string]any{"stringValue": "passy-bar-gateway"}},
					{"key": "service.version", "value": map[string]any{"stringValue": ServiceVersion}},
				},
			},
			"scopeSpans": []map[string]any{{
				"scope": map[string]any{"name": "passybar", "version": ServiceVersion},
				"spans": out,
			}},
		}},
	}
	return json.Marshal(doc)
}

// encodeValue maps Go values onto OTLP's explicitly-typed JSON values.
func encodeValue(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case string:
		return map[string]any{"stringValue": t}, true
	case int:
		return map[string]any{"intValue": strconv.Itoa(t)}, true
	case int64:
		// int64 is serialised as a string: OTLP/JSON keeps 64-bit integers out of JSON's
		// float64 range on purpose.
		return map[string]any{"intValue": strconv.FormatInt(t, 10)}, true
	case float64:
		return map[string]any{"doubleValue": t}, true
	case bool:
		return map[string]any{"boolValue": t}, true
	case []string:
		vals := make([]map[string]any, 0, len(t))
		for _, s := range t {
			vals = append(vals, map[string]any{"stringValue": s})
		}
		return map[string]any{"arrayValue": map[string]any{"values": vals}}, true
	case json.RawMessage:
		return map[string]any{"stringValue": string(t)}, true
	case map[string]any, []any:
		// Structured bodies are sent as JSON text: Laminar accepts a string and shows it
		// as the span's input/output, and encoding them structurally would require the
		// full AnyValue tree for no visible gain.
		raw, err := json.Marshal(t)
		if err != nil {
			return nil, false
		}
		return map[string]any{"stringValue": string(raw)}, true
	default:
		return nil, false
	}
}

func approximateSize(s Span) int {
	n := len(s.TraceID) + len(s.SpanID) + len(s.Name) + 128
	for _, a := range s.Attrs {
		n += len(a.Key) + 24
		if str, ok := a.Val.(string); ok {
			n += len(str)
		}
	}
	return n
}

// CheckHealth reports whether the collector answers /health. Used by the tray so the state
// of tracing is visible without opening anything.
func CheckHealth(ctx context.Context, endpoint string) error {
	url := HealthURL(endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	return nil
}
