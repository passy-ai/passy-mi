package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/otlp"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Trace sinks are where a span goes, and there can be more than one.
//
// The reason is ordinary: the same traffic belongs in two places for two audiences — a
// personal collector watching your own usage, and a company's collector watching the same
// requests against a shared key. One endpoint per document could only express the first.
//
// A sink is selected by card, so "this card feeds work, that one feeds me" is a property of
// the credential rather than of the request. A sink with no card list takes everything,
// which is what every document written before sinks existed means.

// collectorAccount is where the collector credential is kept when it is not in the
// environment. One key serves every sink: they are different servers, not different
// identities.
const collectorAccount = "laminar-project-key"

// sinkKey is the credential for one collector, stored under an account named after the sink
// so a second collector cannot be authenticated with the first one's key.
func (s *Server) sinkKey(sink settings.Sink) string {
	if s.cfg.Keys == nil || sink.ID == "" {
		return ""
	}
	if value, err := s.cfg.Keys.Get(sinkAccount(sink.ID)); err == nil {
		return value
	}
	return ""
}

func sinkAccount(id string) string { return "sink:" + id }

func (s *Server) collectorKey() string {
	if value := strings.TrimSpace(os.Getenv("LMNR_PROJECT_API_KEY")); value != "" {
		return value
	}
	if s.cfg.Keys == nil {
		return ""
	}
	if value, err := s.cfg.Keys.Get(collectorAccount); err == nil {
		return value
	}
	return ""
}

// traceExport answers the panel's original one-target read.
//
// It is kept because the page that asks is still the one that ships, and it now reports the
// first sink: a page with one target is a page with one sink, not a broken one. `sinks`
// carries the full list for the page that will ask for it.
func (s *Server) traceExport(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot().Tracing
	first := settings.Sink{}
	if sinks := cfg.EffectiveSinks(); len(sinks) > 0 {
		first = sinks[0]
	}
	writeJSON(w, map[string]any{
		"data": map[string]any{
			"endpoint":    first.Endpoint,
			"enabled":     first.Enabled,
			"header_name": "Authorization",
			"header_set":  s.collectorKey() != "",
			"project":     first.Project,
		},
		"sinks":   sinkRows(cfg),
		"presets": tracePresets(),
	})
}

// setTraceExport writes the single-target shape back as the default sink.
func (s *Server) setTraceExport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint    string `json:"endpoint"`
		HeaderValue string `json:"headerValue"`
		// A pointer so an absent field means "on": the panel sends the endpoint, and the
		// collector somebody just configured is the one they expect spans at.
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Endpoint) == "" {
		http.Error(w, `{"error":{"message":"point this at a collector URL"}}`, http.StatusBadRequest)
		return
	}
	endpoint := strings.TrimSpace(body.Endpoint)
	if strings.TrimSpace(body.HeaderValue) != "" && s.cfg.Keys != nil {
		// The key is a secret, so it goes where secrets go. The sink keeps its name, never
		// the credential.
		if err := s.cfg.Keys.Set(collectorAccount, strings.TrimSpace(body.HeaderValue)); err != nil {
			http.Error(w, `{"error":{"message":"could not store that key"}}`, http.StatusInternalServerError)
			return
		}
	}

	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		sinks := doc.Tracing.EffectiveSinks()
		sink := settings.Sink{
			ID:       "default",
			Name:     "Default",
			Endpoint: endpoint,
			Project:  doc.Tracing.Project,
			// On unless the caller says otherwise: an endpoint somebody just configured is
			// one they expect spans to arrive at, and a second switch to turn it on was a
			// step that read as "it works" while nothing was sent.
			Enabled: body.Enabled == nil || *body.Enabled,
			Bodies:  doc.Tracing.Bodies,
		}
		if len(sinks) == 0 {
			sinks = []settings.Sink{sink}
		} else {
			sinks[0] = sink
		}
		doc.Tracing = doc.Tracing.WithSinks(sinks)
		return nil
	}); err != nil {
		http.Error(w, `{"error":{"message":"could not save that collector"}}`, http.StatusInternalServerError)
		return
	}
	s.traceExport(w, r)
}

// removeTraceExport stops every export without forgetting where it went: re-enabling is one
// click, and a person who clears the field has not asked to lose the address.
func (s *Server) removeTraceExport(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		sinks := doc.Tracing.EffectiveSinks()
		for i := range sinks {
			sinks[i].Enabled = false
		}
		doc.Tracing = doc.Tracing.WithSinks(sinks)
		return nil
	}); err != nil {
		http.Error(w, `{"error":{"message":"could not stop the export"}}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"removed": true}})
}

// traceSinks lists and replaces the full sink set.
func (s *Server) traceSinks(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, map[string]any{"data": s.sinkRowsWithKeys()})
		return
	}

	var body struct {
		Sinks []settings.Sink `json:"sinks"`
		// Keys is the credential per sink id, for the collectors that need one. It goes to
		// the key store rather than the document, and is never read back out: the panel
		// shows whether a key is set, not what it is.
		Keys map[string]string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the sinks"}}`, http.StatusBadRequest)
		return
	}
	sinks := normaliseSinks(body.Sinks, s.cfg.Store.Snapshot().Tracing)

	// A removed sink takes its credential with it; a key that was typed replaces the one
	// stored under that id.
	kept := map[string]bool{}
	for _, sink := range sinks {
		kept[sink.ID] = true
	}
	for _, old := range s.cfg.Store.Snapshot().Tracing.EffectiveSinks() {
		if !kept[old.ID] && s.cfg.Keys != nil {
			_ = s.cfg.Keys.Delete(sinkAccount(old.ID))
		}
	}
	for id, secret := range body.Keys {
		if !kept[id] || s.cfg.Keys == nil {
			continue
		}
		if strings.TrimSpace(secret) == "" {
			continue
		}
		if err := s.cfg.Keys.Set(sinkAccount(id), secret); err != nil {
			http.Error(w, `{"error":{"message":"could not keep the collector key"}}`, http.StatusInternalServerError)
			return
		}
	}

	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		// A collector on the list is a request for spans to reach it. Collecting is the
		// switch that gates every sink, and adding one while it was off produced a page
		// that said "connected" over an exporter that was told to stay silent.
		if len(sinks) > 0 {
			doc.Tracing.Enabled = true
		}
		doc.Tracing = doc.Tracing.WithSinks(sinks)
		return nil
	}); err != nil {
		http.Error(w, `{"error":{"message":"could not save the sinks"}}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"data": s.sinkRowsWithKeys()})
}

// authHeaderFor is how each collector on the shelf wants its key carried. Laminar takes a
// Bearer token, Langfuse a Basic pair (the panel asks for it already base64'd), and LangSmith
// an x-api-key header.
func authHeaderFor(service string) string {
	switch strings.ToLower(strings.TrimSpace(service)) {
	case "langfuse":
		return "basic"
	case "langsmith":
		return "x-api-key"
	default:
		return ""
	}
}

// normaliseSinks makes a submitted list storable: every sink has an id and a name, an empty
// endpoint is refused rather than saved as a sink that silently discards spans, and the card
// filters are de-duplicated.
func normaliseSinks(submitted []settings.Sink, current settings.Tracing) []settings.Sink {
	out := make([]settings.Sink, 0, len(submitted))
	for _, sink := range submitted {
		endpoint := strings.TrimSpace(sink.Endpoint)
		if endpoint == "" {
			continue
		}
		sink.Endpoint = endpoint
		if sink.ID == "" {
			sink.ID = settings.NewID()
		}
		if sink.Header == "" {
			sink.Header = authHeaderFor(sink.Service)
		}
		if sink.Name == "" {
			sink.Name = hostnameOf(endpoint)
		}
		if sink.Project == "" {
			sink.Project = current.Project
		}
		seen := map[string]bool{}
		cards := sink.Cards[:0]
		for _, id := range sink.Cards {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			cards = append(cards, id)
		}
		sink.Cards = cards
		out = append(out, sink)
	}
	return out
}

// testTraceExport sends one probe span to the chosen sink, or to every enabled sink when no
// id is given. A collector that answers is the only proof an endpoint is right.
func (s *Server) testTraceExport(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot().Tracing
	// No key needed. A collector on this Mac, or a pass-through that authenticates
	// upstream, takes the POST as it is: requiring a key here made the page refuse to
	// test exactly the endpoints that need one least.
	if s.cfg.Spans == nil {
		http.Error(w, `{"error":{"message":"the exporter is not running"}}`, http.StatusServiceUnavailable)
		return
	}

	want := strings.TrimSpace(r.URL.Query().Get("id"))
	probed := 0
	for _, sink := range cfg.EffectiveSinks() {
		if !sink.Enabled {
			continue
		}
		if want != "" && sink.ID != want {
			continue
		}
		key := s.sinkKey(sink)
		if key == "" {
			key = s.collectorKey()
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		err := s.cfg.Spans.SendProbe(ctx, sink, key)
		cancel()
		if err != nil {
			http.Error(w, `{"error":{"message":"`+escapeJSON(err.Error())+`"}}`, http.StatusBadGateway)
			return
		}
		probed++
	}
	if probed == 0 {
		http.Error(w, `{"error":{"message":"no collector is enabled"}}`, http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{
		"delivered": true,
		"spans":     1,
		"sinks":     probed,
		"endpoint":  cfg.EffectiveSinks()[0].Endpoint,
	}})
}

// sinkRowsWithKeys is the panel's answer: what each sink is, and whether a credential is
// stored for it. The secret itself is never returned.
func (s *Server) sinkRowsWithKeys() []map[string]any {
	rows := sinkRows(s.cfg.Store.Snapshot().Tracing)
	for _, row := range rows {
		id, _ := row["id"].(string)
		row["has_key"] = s.sinkKey(settings.Sink{ID: id}) != ""
	}
	return rows
}

// sinkRows is the wire shape of a sink: what the person set, never the key.
func sinkRows(cfg settings.Tracing) []map[string]any {
	sinks := cfg.EffectiveSinks()
	rows := make([]map[string]any, 0, len(sinks))
	for _, sink := range sinks {
		rows = append(rows, map[string]any{
			"id":       sink.ID,
			"name":     sink.Name,
			"endpoint": sink.Endpoint,
			"project":  sink.Project,
			"enabled":  sink.Enabled,
			"bodies":   sink.Bodies,
			"cards":    sink.Cards,
			"service":  sink.Service,
			"header":   sink.Header,
		})
	}
	return rows
}

// localTraces answers the history the gateway kept for itself: every span, whether or not a
// collector was configured, because the local copy is not a cache of somebody else's data.
func (s *Server) localTraces(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 1000 {
		limit = 1000
	}

	var rows []map[string]any
	log := (*otlp.Log)(nil)
	if s.cfg.Spans != nil {
		log = s.cfg.Spans.LocalLog()
		rows = log.Recent(limit)
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	writeJSON(w, map[string]any{
		"data": rows,
		"path": log.Path(),
	})
}

func tracePresets() map[string]any {
	return map[string]any{
		"laminar": map[string]any{
			"endpoint": settings.DefaultTraceEndpoint,
			"label":    "Laminar",
			"hint":     "an endpoint URL and the project key",
		},
	}
}

func hostnameOf(endpoint string) string {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://")
	if i := strings.IndexAny(trimmed, "/"); i > 0 {
		trimmed = trimmed[:i]
	}
	if trimmed == "" {
		return "Collector"
	}
	return trimmed
}

// escapeJSON keeps an upstream error inside the string it belongs to. The message is a
// collector's own words, which can contain quotes.
func escapeJSON(message string) string {
	encoded, err := json.Marshal(message)
	if err != nil {
		return "the collector did not answer"
	}
	return strings.Trim(string(encoded), `"`)
}

// compile-time proof the probe path stays wired to the exporter.
var _ = otlp.Span{}

// historyExport is the panel's "export history" file: every request and every span this
// machine kept, as one document.
//
// It reads the database, not the files beside it. The files are what the database was
// imported from, and after that import they stop growing, so an export built from them
// quietly omitted everything recorded since.
func (s *Server) historyExport(w http.ResponseWriter, r *http.Request) {
	requests := []limits.Record{}
	if s.cfg.Ledger != nil {
		requests = append(requests, s.cfg.Ledger.Since(time.Time{})...)
	}

	spans := []map[string]any{}
	if s.cfg.Spans != nil {
		if log := s.cfg.Spans.LocalLog(); log != nil {
			spans = log.Recent(100000)
		}
	}

	writeJSON(w, map[string]any{
		"exported_at": time.Now().UTC().Format(time.RFC3339),
		"requests":    requests,
		"traces":      spans,
		"counts": map[string]int{
			"requests": len(requests),
			"traces":   len(spans),
		},
	})
}

// ingestTraces is the pass-through collector endpoint: POST /v1/traces.
//
// An agent that already speaks OpenTelemetry (opencode, pi, anything with an OTLP exporter)
// only needs one URL, and it should be this one. Without it that POST was treated as a model
// request and forwarded to a provider, which answered 404 about a model called after nothing at
// all: the agent saw "tracing failed" and the gateway spent a request.
func (s *Server) ingestTraces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":{"message":"POST only"}}`, http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		http.Error(w, `{"error":{"message":"could not read that"}}`, http.StatusBadRequest)
		return
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		http.Error(w, `{"error":{"message":"that is not an OTLP JSON document"}}`, http.StatusBadRequest)
		return
	}
	if _, ok := envelope["resourceSpans"]; !ok {
		if _, isLogs := envelope["resourceLogs"]; !isLogs {
			http.Error(w, `{"error":{"message":"that is not an OTLP JSON document"}}`, http.StatusBadRequest)
			return
		}
	}

	cfg := s.cfg.Store.Snapshot().Tracing
	if !cfg.Enabled || (cfg.Forward != nil && !*cfg.Forward) || s.cfg.Spans == nil {
		// Nothing is being collected, and a collector endpoint that answers 200 while dropping
		// everything is worse than one that says so.
		http.Error(w, `{"error":{"message":"trace forwarding is off in Settings"}}`, http.StatusServiceUnavailable)
		return
	}

	forwarded := 0
	for _, sink := range cfg.EffectiveSinks() {
		if !sink.Enabled {
			continue
		}
		key := s.sinkKey(sink)
		if key == "" {
			key = s.collectorKey()
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		err := s.cfg.Spans.ForwardRaw(ctx, settings.Tracing{
			Enabled: true, Endpoint: sink.Endpoint, Project: sink.Project, Bodies: cfg.Bodies,
		}, "", key, body)
		cancel()
		if err != nil {
			http.Error(w, `{"error":{"message":"`+escapeJSON(err.Error())+`"}}`, http.StatusBadGateway)
			return
		}
		forwarded++
	}
	if forwarded == 0 {
		http.Error(w, `{"error":{"message":"no collector is enabled"}}`, http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]any{"partialSuccess": map[string]any{}, "sinks": forwarded})
}
