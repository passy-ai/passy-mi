// Package gateway is the localhost proxy: authentication, forwarding, and the bookkeeping
// that has to happen exactly once per request.
//
// Three invariants worth stating, because each one has a failure mode that is invisible
// until money is gone or a stream is broken:
//
//   - The listener binds 127.0.0.1 and nothing else. The address reported is the one the
//     kernel actually bound, read back from the listener, not the one we asked for.
//   - Every request carries the app's gateway key, compared in constant time. Without it
//     any local process could spend the user's provider credits.
//   - A reservation taken for a request is released on every exit path, including the ones
//     that never reach the provider. A leaked reservation makes a key look spent forever.
package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/otlp"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// maxRequestBody bounds what we will buffer to inspect. A completion request larger than
// this is rejected rather than forwarded: the alternative is buffering an unbounded body
// from a local process we do not trust.
const (
	maxRequestBody   = 16 << 20
	maxCapturedBody  = 64 << 10
	upstreamTimeout  = 180 * time.Second
	streamIdleWindow = 180 * time.Second
)

// GatewayHeader lets a client present the app's key without occupying Authorization, which
// belongs to the provider. Both spellings are accepted so OpenAI-shaped clients work by
// pointing their api_key at this app.
// Every header this gateway adds is namespaced to the product, because "X-Passy" is a family
// name and a header has to be specific enough that a proxy in between, or a person reading a
// trace, can tell which Passy thing sent it.
const (
	GatewayHeader = "X-Passy-Mi-Gateway-Key"
	// LegacyGatewayHeader is what earlier builds accepted. Read, never written: a client
	// configured against an older gateway keeps working, and a new one never learns a name
	// we are retiring.
	LegacyGatewayHeader = "X-Passy-Gateway-Key"
	ServedByHeader      = "X-Passy-Mi-Served-By"
	MissingHeader       = "X-Passy-Mi-Missing-Providers"
)

// gatewayKeyHeader reads the card key under either name, so a client configured against an
// older build is not refused by a rename.
func gatewayKeyHeader(r *http.Request) string {
	if value := strings.TrimSpace(r.Header.Get(GatewayHeader)); value != "" {
		return value
	}
	return strings.TrimSpace(r.Header.Get(LegacyGatewayHeader))
}

// Config is everything the server needs from the rest of the app.
type Config struct {
	Store  *settings.Store
	Keys   Keys
	Ledger *limits.Ledger
	Spans  *otlp.Exporter
	Logger *log.Logger
	// WarmModels asks every connection for its model list once at boot, so the first request
	// is routed by who serves the model rather than by the vendor guessed from its name.
	// Off in tests, where the fake upstream counts calls.
	WarmModels bool
}

// Server is the proxy and the listener it owns.
// Keys is the Keychain, as this package uses it: read a secret by account id, write one,
// delete one. An interface rather than the concrete store so the catalogue and the proxy
// can be tested without a real login keychain — which, headless, can block on a prompt.
type Keys interface {
	Get(account string) (string, error)
	Set(account, secret string) error
	Delete(account string) error
}

type Server struct {
	cfg  Config
	http *http.Server
	ln   net.Listener
	// The IPv6 loopback listener, when the port was free there too. `localhost` resolves to
	// ::1 first on macOS, so a v4-only listener is an address an agent reaches only if it
	// was told the dotted quad; with this one the name works as well.
	ln6  net.Listener
	addr string
	log  *log.Logger
	// The merged model list, so an agent that discovers models on every run does not ask
	// every provider each time.
	cat catalogueCache
	// Plan windows are the vendor's own numbers: read rarely, reused for a minute.
	planCache planCache
	// quota is the last limit each connection's own responses reported. Passive, free, and the
	// only source that keeps working while an on-demand usage endpoint is being refused.
	quota quotaState
}

// New builds a server. It does not bind yet.
func New(cfg Config) *Server {
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}
	s := &Server{cfg: cfg, log: logger}
	s.http = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 20 * time.Second,
		// No WriteTimeout: a streamed completion can legitimately take minutes, and a write
		// deadline would cut it off mid-answer.
		IdleTimeout: 120 * time.Second,
		ErrorLog:    logger,
	}
	return s
}

// Start binds 127.0.0.1 on a free port and serves in the background.
//
// The port is ephemeral by design: a fixed one collides with whatever else the user runs,
// and the real address is written back to settings so clients can read it.
func (s *Server) Start() (string, error) {
	// The port is the product's address now. Agents get the base URL written once, so a
	// port chosen fresh at every boot would mean editing every agent after every restart.
	// An occupied port falls back to an ephemeral one rather than refusing to start: a
	// gateway nobody can reach is worse than one at an address the panel can still show.
	port := s.cfg.Store.Snapshot().Port
	// A helper that is already going away still holds its listener for a moment, and the
	// panel relaunches one right after a crash or an update. Giving up on the first refusal
	// moved the whole gateway to a new port, which every agent on the machine had written
	// down: the endpoint answered, at an address nobody was calling. A few seconds of
	// retrying is the difference between "back" and "moved".
	var ln net.Listener
	var err error
	for attempt := 0; ; attempt++ {
		ln, err = net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil || port <= 0 || attempt >= 20 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil && port > 0 {
		s.log.Printf("port %d is taken (%v); falling back to an OS-assigned port", port, err)
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return "", err
	}

	// Read back what the kernel bound rather than trusting the request. If this is not a
	// loopback address, close and fail loudly: a LAN-reachable proxy is a credential leak.
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		ln.Close()
		return "", fmt.Errorf("refusing to serve on non-loopback address %q", ln.Addr().String())
	}

	s.ln = ln
	s.addr = ln.Addr().String()
	s.log.Printf("gateway listening on %s (verified loopback: %v, port %d)", s.addr, tcpAddr.IP.IsLoopback(), tcpAddr.Port)

	go func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Printf("gateway stopped: %v", err)
		}
	}()

	// The same handler on IPv6 loopback, so `localhost` reaches the gateway on machines that
	// resolve it to ::1 before 127.0.0.1. Only when the requested port was actually bound:
	// an ephemeral fallback port has no name anyone wrote down. A refused ::1 is not a
	// failure — another process may hold it — but it is worth a line, because from then on
	// the name on that port belongs to that other process.
	if port > 0 && tcpAddr.Port == port {
		if ln6, err6 := net.Listen("tcp", "[::1]:"+strconv.Itoa(port)); err6 == nil {
			s.ln6 = ln6
			go func() {
				if err := s.http.Serve(ln6); err != nil && !errors.Is(err, http.ErrServerClosed) {
					s.log.Printf("gateway (IPv6 loopback) stopped: %v", err)
				}
			}()
			s.log.Printf("also listening on [::1]:%d, so localhost reaches the gateway", port)
		} else {
			s.log.Printf("IPv6 loopback port %d is taken (%v); `localhost` reaches that server, not this one", port, err6)
		}
	}
	// Written before the catalogue is built, because the catalogue prints these handles.
	s.assignNicks()
	// The model index that routing uses is built once, off the request path.
	s.WarmCatalogue()
	return s.addr, nil
}

// Addr is the verified listening address, or "" before Start.
func (s *Server) Addr() string { return s.addr }

// BaseURL is what a client should be configured with.
func (s *Server) BaseURL() string {
	if s.addr == "" {
		return ""
	}
	return "http://" + s.addr + "/v1"
}

// Close shuts the listeners down.
func (s *Server) Close(ctx context.Context) error {
	if s.ln6 != nil {
		_ = s.ln6.Close()
	}
	return s.http.Shutdown(ctx)
}

// requestState is per-request bookkeeping shared between the handler, the Director and the
// response tap. ReverseProxy is one instance for the whole server, so per-request state can
// only travel in the context.
type requestState struct {
	provider settings.Provider
	// The card that authenticated this request. Empty for the legacy app-wide key, which
	// has no identity to record.
	card settings.Card
	// What the caller said it was. Read from the incoming request, because only the client
	// knows, and it is what tells one coding tool's spend from another's.
	// The session the caller named, from the headers it already sends. It groups one run's
	// requests, which is the unit someone debugging a run actually asks about.
	session      string
	reserve      *limits.Reservation
	start        time.Time
	traceID      string
	spanID       string
	parentSpanID string
	streamed     bool

	mu       sync.Mutex
	finished bool
	captured []byte // response body, only when bodies are enabled
	input    []byte // request body, only when bodies are enabled
	usage    usage
	// What the input counter means on this path. Set by the path, because the same
	// "input_tokens" key means different things on Anthropic and OpenAI-shaped wires.
	usageShape usageShape

	exporter *otlp.Exporter
	bodies   bool
	// How this request is priced when it finishes. The server's catalogue is the source the
	// Models page shows, so the ledger and that page cannot disagree about a row's rate.
	price     func(settings.Provider, string, priceableUsage) requestPrice
	respModel string // parsed from every chunk; metadata only, never retained
	reqModel  string // parsed from the request; metadata only, never retained
	// secret is the provider credential, held for the life of this request only so the
	// Director does not have to re-enter the Keychain mid-flight.
	secret string
	// oauth is set when that credential is a subscription login rather than an API key.
	oauth *oauth.Credential

	// canRetry says another connection is waiting behind this one, and retry is set when a
	// retryable answer turned this attempt into a rehearsal. Nothing has been written to
	// the caller in that case, which is what makes trying again allowed at all.
	canRetry bool
	retry    bool
}

type usage struct {
	input  int64
	output int64
	// Prompt tokens served from a cache the provider kept, and tokens spent writing it.
	// Both are reported in the same payload as the totals, under different names on each
	// family, and folding them into input would hide the largest cost difference there is.
	cacheRead   int64
	cacheCreate int64
	cacheMiss   int64
	// Anthropic splits an ephemeral write by lifetime. The total above is still what the
	// row displays; these two decide which write rate is charged.
	cacheCreate5m int64
	cacheCreate1h int64
	reported      bool
	estimated     bool
}

// usageShape says how the provider's input count was built. Anthropic's input excludes cache;
// OpenAI and DeepSeek's prompt counts include it. Comparing cache counts against the wrong
// shape is what made the same tokens charge twice.
type usageShape uint8

const (
	usageShapeInputExcludesCache usageShape = iota
	usageShapeInputIncludesCache
)

// canonicalUsage turns the raw counters into four disjoint buckets. The ledger stores the
// uncached input only, so a cached prompt is priced once.
func canonicalUsage(u usage, shape usageShape) (priceableUsage, int64) {
	read := u.cacheRead
	write5m, write1h := u.cacheCreate5m, u.cacheCreate1h
	if write5m+write1h == 0 {
		write5m = u.cacheCreate
	}
	// A provider that reports the total and a lifetime split can leave a remainder the
	// split does not name. The remainder has no better known lifetime than the short one.
	if u.cacheCreate > write5m+write1h {
		write5m += u.cacheCreate - (write5m + write1h)
	}
	input := u.input
	if shape == usageShapeInputIncludesCache {
		input = u.input - read - u.cacheCreate
		if input < 0 {
			input = 0
		}
		// A provider that reports the cache miss count but no total still says what the
		// uncached input was.
		if u.input == 0 && u.cacheMiss > 0 {
			input = u.cacheMiss
		}
	}
	return priceableUsage{
		Input:        input,
		Output:       u.output,
		CacheRead:    read,
		CacheWrite:   write5m,
		CacheWrite1h: write1h,
	}, write5m + write1h
}

type stateKey struct{}

func stateFrom(ctx context.Context) *requestState {
	st, _ := ctx.Value(stateKey{}).(*requestState)
	return st
}

// ServeHTTP authenticates, admits, and forwards.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A health endpoint is how the tray shows reachability without opening anything. It
	// reports only that the process answers, and reveals nothing a local process cannot
	// already see from the listening socket.
	if r.URL.Path == "/health" || r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","service":"passy-bar-gateway"}`)
		return
	}

	// The panel's reads never leave the machine and never touch a credential: they are
	// this process describing its own ledger.
	// The CLIProxyAPI management subset: the same sign-ins and the same pool, under the names
	// another app already calls.
	if s.managementRoute(w, r) {
		return
	}
	if s.localRoute(w, r) {
		return
	}
	if s.localMutation(w, r) {
		return
	}

	cfg := s.cfg.Store.Snapshot()
	// The model list is how an agent discovers what it may call, which it does before it
	// has been handed a card. Serving it unauthenticated is a setting, not a default
	// hidden in the code: "with or without keys" is the user's call.
	//
	// A card is a virtual key over several providers, so its list is the union of theirs.
	// Answered here rather than by the proxy: forwarding `/v1/models` to one provider
	// described the card as a single connection.
	if isCatalogueRequest(r) {
		card, ok := authorized(cfg, r)
		// A presented credential that does not authorize is refused even when the list is
		// open. Open means "asks without a key", not "any key will do": an agent with a
		// mistyped card would otherwise be handed the full catalogue and then fail on
		// every call it makes from it.
		if !ok && (credentialPresent(r) || !cfg.ServeModels) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="passy-bar-gateway"`)
			http.Error(w, `{"error":{"message":"missing or invalid card key"}}`, http.StatusUnauthorized)
			return
		}
		s.catalogue(w, providersFor(cfg, card))
		return
	}
	card, ok := authorized(cfg, r)
	if !ok {
		// No detail, no echo of what they sent: an unauthenticated caller learns only that
		// they are unauthenticated.
		w.Header().Set("WWW-Authenticate", `Bearer realm="passy-bar-gateway"`)
		http.Error(w, `{"error":{"message":"missing or invalid card key"}}`, http.StatusUnauthorized)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		http.Error(w, `{"error":{"message":"could not read request body"}}`, http.StatusBadRequest)
		return
	}
	if len(body) > maxRequestBody {
		http.Error(w, `{"error":{"message":"request body too large"}}`, http.StatusRequestEntityTooLarge)
		return
	}
	_ = r.Body.Close()

	// The Messages schema has no system role, so a system turn inside `messages` becomes part
	// of the top-level prompt before the body goes anywhere. Claude Code sends its environment
	// block that way on every call, and the alternative is refusing a client that cannot stop
	// sending it. The OpenAI-shaped route allows the same turn, so it is left alone.
	if anthropicMessagesPath(r.URL.Path) {
		if folded, changed := foldSystemTurns(body); changed {
			body = folded
		}
	}

	// The body is read before the connection is chosen, because a card may cover several
	// providers and it is the model that says which one answers.
	model := modelFromBody(body)
	// A model may name the connection it wants: `claude-code/claude-sonnet-4-5`. Two seats can
	// carry one model, and the prefix is how a caller says which. An id that already carries a
	// vendor path keeps it, so `passy/aws-bedrock/claude-opus-5` names the route and the model
	// rather than nesting a second vendor.
	whole := model
	requested := ""
	if slash := strings.Index(model, "/"); slash > 0 {
		requested, model = model[:slash], model[slash+1:]
	}
	// A model the vendor marks retired is not served on any connection. Forwarding one lets
	// the seat refuse it in its own words, which reads as a quota or a bad request rather than
	// as "that model is gone"; the catalogue stopped listing these for the same reason.
	if strings.HasSuffix(model, "-disabled") {
		http.Error(w, fmt.Sprintf(`{"error":{"message":%q}}`, "no connection serves "+whole), http.StatusNotFound)
		return
	}
	candidates, err := s.candidates(cfg, card, model)
	if requested != "" {
		var named []settings.Provider
		for _, provider := range candidates {
			if answersTo(provider, requested) {
				named = append(named, provider)
			}
		}
		if len(named) > 0 {
			candidates = named
			// The upstream is told the model it knows. The prefix was for this gateway.
			body = withModel(body, model)
		} else if served := s.servedAsWhole(cfg, card, requested, whole); len(served) > 0 {
			// The model's own id starts with a connection's name. Passy lists
			// `passy/gpt-oss-20b`, so `passy/gpt-oss-20b` is both a route prefix plus a bare
			// name (which that seat does not serve) and the model's whole id (which it does).
			// The catalogue already knows which reading is true, and the id is left as the
			// caller wrote it because that is the string the upstream accepts.
			candidates = served
		} else if served := s.servesThisModel(cfg, card, whole); len(served) > 0 {
			// The id's own first segment is a vendor path, not a connection name. The
			// gateway lists `MiniMaxAI/MiniMax-M2.5` and `Qwen/Qwen3.6-Plus`, and reading
			// the segment before the slash as a seat made it answer "no connection named
			// MiniMaxAI" for a model it had just advertised to the caller.
			candidates = served
		} else if aliasOnly := s.byAlias(cfg, card, requested); len(aliasOnly) > 0 {
			// The prefix names a connection on this card whose kind the model index did not
			// attribute to it. `gpt-oss-20b` is also a Codex model, so the kind filter kept
			// only Codex and the named seat was dropped before it could be asked. A caller who
			// wrote a connection's name asked for that connection; the seat itself is the
			// authority on whether it knows the model, and it answers in its own words.
			candidates = aliasOnly
			// The prefix was for this gateway, so the upstream is told the model it knows.
			// Without this the seat was asked for `ocgodemo/claude-haiku-5-5` and answered
			// that the model is not in the plan: the name of a connection, read as a model.
			body = withModel(body, model)
		} else {
			http.Error(w, fmt.Sprintf(`{"error":{"message":%q}}`, "no connection named "+requested+" serves "+model), http.StatusNotFound)
			return
		}
	}
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":{"message":%q}}`, err.Error()), http.StatusServiceUnavailable)
		return
	}

	// One trace for the logical request, a span per attempt: "the second seat answered"
	// only means something in a view that also shows the first one refusing.
	traceID, spanID := otlp.NewIDs()
	// A W3C traceparent from the agent wins over the id we would invent: the agent already
	// recorded the tool call that caused this completion, and a trace of its own here would be
	// a second, unrelated story about the same work.
	parentSpanID := ""
	if parentTrace, parentSpan, ok := otlp.ParseTraceparent(r.Header.Get("traceparent")); ok {
		traceID, parentSpanID = parentTrace, parentSpan
	}
	for index, provider := range candidates {
		if s.attempt(w, r, cfg, card, provider, model, body, traceID, spanID, parentSpanID, index+1 < len(candidates)) {
			continue
		}
		return
	}
}

// attempt tries one connection.
//
// It reports whether the caller should try the next one: true only when nothing reached the
// caller and the upstream refused in a way a different connection may answer differently.
func (s *Server) attempt(
	w http.ResponseWriter, r *http.Request, cfg settings.Settings, card settings.Card,
	provider settings.Provider, model string, body []byte, traceID, spanID, parentSpanID string, canRetry bool,
) (retry bool) {
	usageShape := usageShapeInputExcludesCache
	if provider.Kind != "anthropic" {
		usageShape = usageShapeInputIncludesCache
	}
	st := &requestState{
		provider:     provider,
		usageShape:   usageShape,
		card:         card,
		session:      sessionFor(r),
		start:        time.Now(),
		traceID:      traceID,
		spanID:       spanID,
		parentSpanID: parentSpanID,
		exporter:     s.cfg.Spans,
		bodies:       cfg.Tracing.Bodies,
		price:        s.priceFor,
		canRetry:     canRetry,
	}
	// The request's model is metadata, not a body: it belongs on the span whether or not the
	// user allowed prompt text to leave the machine.
	st.reqModel = model
	if st.bodies {
		st.input = truncate(body, maxCapturedBody)
	}

	// Resolve the provider credential now, before any admission or forwarding. A key that
	// cannot be read is a hard stop: forwarding without it sends an unauthenticated request
	// to the provider and reports the provider's 401 as if it were the user's mistake.
	//
	// A subscription connection is the exception: its credential is the CLI's login, not a
	// key, and asking the key store for it would fail before the login was ever considered.
	if provider.Auth != "oauth" {
		secret, keyErr := s.cfg.Keys.Get(provider.KeyID)
		if keyErr != nil || secret == "" {
			// The account id is safe to log; the secret is not, and never appears here.
			s.log.Printf("provider key unavailable: provider=%s account=%s err=%v",
				provider.Name, provider.KeyID, keyErr)
			http.Error(w, `{"error":{"message":"provider key is not readable from the keychain; re-add it in the menu bar app"}}`,
				http.StatusBadGateway)
			return false
		}
		st.secret = secret
	}
	// A subscription connection is not a key: it holds a login from a CLI, which may need
	// refreshing and which the provider only accepts alongside its own beta flags.
	if provider.Auth == "oauth" && !routable(provider) {
		http.Error(w, `{"error":{"message":"this login is imported, but routing it needs a protocol translation a later version adds. Claude Code is routable today."}}`,
			http.StatusNotImplemented)
		return false
	}
	if provider.Auth == "oauth" {
		credential, err := s.credential(provider)
		if err != nil || credential.Access == "" {
			s.log.Printf("subscription credential unavailable: provider=%s err=%v", provider.Name, err)
			http.Error(w, `{"error":{"message":"this subscription login could not be read; sign in with that CLI again"}}`,
				http.StatusBadGateway)
			return false
		}
		st.oauth = &credential
	}

	// Admit before forwarding. The estimate is a quarter of the body plus this key's mean
	// output, so a burst of parallel requests reserves in proportion to what it will cost.
	estimate := s.cfg.Ledger.Estimate(provider.KeyID, len(body))
	reserve, ok := s.cfg.Ledger.Admit(
		cfg.Limits, provider.KeyID, provider.Kind, st.reqModel, estimate,
	)
	if !ok {
		st.finish(limits.Record{Model: ""}, http.StatusTooManyRequests)
		// Name the connection. "subscription limit reached for this key" was the same sentence for
		// every seat on the card, so a caller could not tell which one to wait for, and an agent
		// reading it had no reason to try another route.
		http.Error(w, fmt.Sprintf(`{"error":{"type":"rate_limit_error","message":%q}}`,
			"limit reached on "+provider.Name+". This connection is out of allowance for now."),
			http.StatusTooManyRequests)
		return false
	}
	st.reserve = reserve

	// The reservation is released here whatever happens next, including a panic in the
	// proxy. finish() is idempotent, so the normal path settles the real numbers and this
	// defer becomes a no-op.
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Printf("gateway recovered from panic: %v", rec)
		}
		st.finish(limits.Record{}, 0)
	}()

	// A Codex plan answers on its own backend in the Responses schema, so it is translated
	// rather than reverse-proxied: nothing on that host accepts the caller's body as it
	// stands, and its path is not the caller's path.
	if st.oauth != nil && st.provider.Login == string(oauth.Codex) {
		s.forwardCodex(w, r, st, body)
		return false
	}

	// Antigravity is the same situation with a different envelope: Cloud Code Assist takes a
	// Gemini call wrapped in `{model, project, request}`, so the body and the path both differ
	// from the caller's.
	if st.oauth != nil && st.provider.Login == string(oauth.Antigravity) {
		s.forwardAntigravity(w, r, st, body)
		return false
	}

	// An Anthropic connection is another provider whose wire is not the caller's. A default
	// OpenAI-shaped call is translated into a Messages request and sent to /v1/messages; a
	// caller already speaking Messages is left on the generic path below.
	if st.provider.Kind == "anthropic" && anthropicNeedsTranslation(r.URL.Path) {
		s.forwardAnthropic(w, r, st, body)
		return false
	}

	// A Claude plan request is refused unless the CLI's attribution line is inside the
	// system prompt. Claude Code writes it; any other client (an OpenAI-shaped agent, a
	// script, another CLI) gets it added here rather than being told its plan is exhausted.
	if st.oauth != nil && st.provider.Login == string(oauth.ClaudeCode) {
		body = withClaudeBilling(r.URL.Path, body)
	}

	// Rebuild the request so the reverse proxy sees a clean, replayable body.
	outReq := r.Clone(context.WithValue(r.Context(), stateKey{}, st))
	outReq.Body = io.NopCloser(strings.NewReader(string(body)))
	outReq.ContentLength = int64(len(body))
	outReq.RequestURI = ""

	s.proxy().ServeHTTP(w, outReq)
	return st.retry
}

// copilotPath drops the /v1 prefix for GitHub Copilot.
//
// api.githubcopilot.com is not an OpenAI base URL with a version segment: it answers
// /chat/completions and /models, and a call to /v1/chat/completions is a 404 that reads like
// a dead login. Every caller speaks the OpenAI shape, so the translation is one prefix.
// openCodeBasePath is the base a request belongs at on the Go plan. One plan is served under
// four shapes, and its own catalogue names them: chat completions, the Responses API and
// embeddings under /go/openai/v1, the Anthropic Messages shape under /go/anthropic/v1, Google
// under /go/google/v1beta. A Claude model asked for through /v1/messages went to the chat
// base, which answers a bare 404 with no body, so an agent that speaks Anthropic could not use
// one model of this connection while a chat-shaped agent could use all of them.
func openCodeBasePath(basePath, incoming string) string {
	if !strings.HasPrefix(incoming, "/v1/messages") {
		return basePath
	}
	return strings.Replace(basePath, "/openai/", "/anthropic/", 1)
}

func copilotPath(st *requestState, path string) string {
	if st == nil || st.oauth == nil || st.oauth.Kind != oauth.Copilot {
		return path
	}
	if strings.HasPrefix(path, "/v1/") {
		return strings.TrimPrefix(path, "/v1")
	}
	return path
}

// authorized resolves the presented credential to a card, comparing in constant time.
//
// Cards first, then the app's own gateway key — and only while no card exists. That second
// path is a migration bridge, not a feature: before cards, one shared secret was the only
// way in, and an agent already configured with it should not start failing the moment cards
// arrive. Once a card exists the bridge closes, because a key that can use every provider
// and cannot be told apart from any other client is exactly the ambiguity cards remove.
// presentedCredential is the credential a caller offered, if any, from any header we accept.
//
// One function rather than a chain repeated per caller. `authorized` read three headers and
// `credentialPresent` read two, and the one it missed was `X-Api-Key` — so a client that
// speaks anthropic-messages and sent a wrong key was not recognised as having tried to
// authenticate at all, and an open list handed it the whole catalogue instead of a refusal.
// That is the shape of "my Claude-only key shows every model": the key was wrong, and the
// endpoint answered as though none had been sent.
func presentedCredential(r *http.Request) string {
	if value := gatewayKeyHeader(r); value != "" {
		return value
	}
	// An Anthropic-shaped client authenticates with x-api-key, not a bearer token: an agent
	// told to speak anthropic-messages would otherwise be refused a valid card and told the
	// endpoint had no models.
	if value := strings.TrimSpace(r.Header.Get("X-Api-Key")); value != "" {
		return value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return ""
}

func authorized(cfg settings.Settings, r *http.Request) (settings.Card, bool) {
	presented := presentedCredential(r)
	if presented == "" {
		return settings.Card{}, false
	}
	// Every card is compared, in constant time, rather than looking the token up in a map:
	// a map lookup on a secret is a timing side channel, and the list is one per agent.
	for _, card := range cfg.Cards {
		// An archived card is not a credential. Its token is kept so restoring is one
		// switch, and a kept token that still routed would make "archived" a label.
		if card.Archived {
			continue
		}
		if card.Token != "" &&
			subtle.ConstantTimeCompare([]byte(presented), []byte(card.Token)) == 1 {
			return card, true
		}
	}
	// The gateway's own key is this machine's operator credential, and it is the one a
	// person has in hand when they point a tool at the endpoint. It used to be accepted
	// only while no card existed, so the moment the first card was made the key stopped
	// working: an agent discovered on this endpoint was told "missing or invalid card key",
	// which reads as the endpoint being unreachable. An empty card means every provider.
	if want := cfg.GatewayKey; want != "" &&
		subtle.ConstantTimeCompare([]byte(presented), []byte(want)) == 1 {
		return settings.Card{}, true
	}
	return settings.Card{}, false
}

// candidates is candidatesForCard, ordered by who actually lists the model.
//
// The kind match below is a guess about a vendor made from the model's name. The catalogue
// is the fact: it asked every connection in scope what it serves. When it names this model,
// the connections whose kind it names go first, which is how an Antigravity model stops
// being sent to the Claude Code seat that answers "model not found" for it.
// servedAsWhole answers "is this id a model in its own right on the connection it names?".
//
// The catalogue is the only thing that can say: `passy/aws-bedrock/claude-opus-5` is a route
// prefix plus a model, while `passy/gpt-oss-20b` is a model whose own id begins with the
// connection's name. Both readings start with the same string, and guessing split the id
// into a model the seat had never listed.
func (s *Server) servedAsWhole(cfg settings.Settings, card settings.Card, requested, whole string) []settings.Provider {
	providers := providersFor(cfg, card)
	kinds := s.kindsForModel(providers, whole)
	if len(kinds) == 0 {
		return nil
	}
	var served []settings.Provider
	for _, provider := range providers {
		if provider.Disabled || provider.LimitsOnly {
			continue
		}
		if !answersTo(provider, requested) {
			continue
		}
		if kinds[provider.Kind] {
			served = append(served, provider)
		}
	}
	return served
}

// servesThisModel is the fallback for an id whose first segment is part of the model's own
// name. The catalogue is the only thing that can tell the two readings apart, so it decides:
// an id it lists for these connections routes on the whole string, as the caller wrote it.
func (s *Server) servesThisModel(cfg settings.Settings, card settings.Card, whole string) []settings.Provider {
	providers := providersFor(cfg, card)
	kinds := s.kindsForModel(providers, whole)
	if len(kinds) == 0 {
		return nil
	}
	var served []settings.Provider
	for _, provider := range providers {
		if provider.Disabled || provider.LimitsOnly {
			continue
		}
		if kinds[provider.Kind] {
			served = append(served, provider)
		}
	}
	return served
}

// byAlias is the connection the caller named, without asking the model index about it.
func (s *Server) byAlias(cfg settings.Settings, card settings.Card, requested string) []settings.Provider {
	var found []settings.Provider
	for _, provider := range providersFor(cfg, card) {
		if provider.Disabled || provider.LimitsOnly {
			continue
		}
		if answersTo(provider, requested) {
			found = append(found, provider)
		}
	}
	return found
}

func (s *Server) candidates(cfg settings.Settings, card settings.Card, model string) ([]settings.Provider, error) {
	ordered, err := candidatesForCard(cfg, card, model)
	if err != nil || len(ordered) < 2 {
		return ordered, err
	}
	kinds := s.kindsForModel(providersFor(cfg, card), model)
	if len(kinds) == 0 {
		// The index does not name this model, which on a warm gateway means the connection
		// that serves it has not been read yet. Falling back to card order sent a Claude
		// model to a ChatGPT plan, which answered "not supported with a ChatGPT account":
		// a real error about the wrong account rather than about the model. The family is
		// in the name, so it decides here.
		// Only for a bare name. `aws-bedrock/claude-haiku-4-5` is a model whose own id carries
		// a vendor path, and reading "claude" out of it sent a Passy model to the Claude seat,
		// which then refused it under a name no caller wrote.
		if family := familyKind(model); family != "" && !strings.Contains(model, "/") {
			kinds = map[string]bool{family: true}
		} else {
			return ordered, nil
		}
	}
	var serves, rest []settings.Provider
	for _, provider := range ordered {
		if kinds[provider.Kind] {
			serves = append(serves, provider)
			continue
		}
		rest = append(rest, provider)
	}
	if len(serves) == 0 {
		// The catalogue did not name any of this card's connections, so its answer does not
		// apply to them and the kind order stands.
		return ordered, nil
	}
	// Only the connections that list the model. The rest used to be appended as fallbacks, and
	// that is how a request for a Claude model came back "not supported when using Codex with a
	// ChatGPT account": one connection failed and the next vendor on the card was tried with a
	// model it had never heard of. A fallback is a second attempt at the same thing, not a
	// different thing.
	_ = rest
	return serves, nil
}

// aliasOf is a connection's alias: its name, lowercased and hyphenated. Reserved vendor words
// are not aliases, because they would shadow the vendor they name.
// prefixOf is the segment a connection's models are addressable under: the family's short
// name when there is one, else the slug of the label.
//
// Everything that addresses a connection by prefix reads this, so the catalogue's qualified
// ids, the route that serves them and the served-by header cannot drift apart.
func prefixOf(provider settings.Provider) string {
	// A cleared handle means the models are addressed by the provider's own ids, so there is
	// no segment to add. Not the same as a connection that never had one, which still gets
	// its family's name so an agent config written last year keeps working.
	if provider.NoPrefix {
		return ""
	}
	if provider.Nick != "" {
		return provider.Nick
	}
	if prefix := familyPrefix(provider.Login, provider.Kind); prefix != "" {
		return prefix
	}
	return aliasOf(provider.Name)
}

// answersTo reports whether a caller naming `requested` means this connection.
//
// The family's short name first, and the label's own slug as well, because both are in
// agents' configs and in this repo's own documentation: `claude-code/claude-opus-4-1` was
// the only spelling before the family name existed, and dropping it would silently stop
// routing the setups that already have it written down.
func answersTo(provider settings.Provider, requested string) bool {
	if strings.EqualFold(prefixOf(provider), requested) {
		return true
	}
	return strings.EqualFold(aliasOf(provider.Name), requested)
}

// aliasOf is the label as an addressable slug, which is right for a name a person chose.
func aliasOf(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastHyphen := true
	for _, r := range lower {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastHyphen = false
		default:
			if !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if reservedAlias(slug) {
		return ""
	}
	return slug
}

// reservedAlias reports whether a slug is a vendor's own name. Those cannot be a connection's
// alias: every catalogue id is sorted by the family, so a connection answering to `openai`
// would shadow the vendor it names.
func reservedAlias(slug string) bool {
	switch slug {
	case "openai", "anthropic", "google", "gemini", "xai", "meta", "mistral", "groq",
		"nvidia", "deepseek", "openrouter":
		return true
	}
	return false
}

// familyKind is the vendor a model's own name points at, for the case where the catalogue has
// not been read yet. It is a hint about spelling, never a substitute for the index: a model the
// catalogue knows is routed by the connection that lists it.
func familyKind(model string) string {
	name := strings.ToLower(model)
	if slash := strings.LastIndex(name, "/"); slash >= 0 {
		name = name[slash+1:]
	}
	switch {
	case strings.HasPrefix(name, "claude"):
		return "anthropic"
	case strings.HasPrefix(name, "gemini"):
		return "google"
	case strings.HasPrefix(name, "grok"):
		return "xai"
	case strings.HasPrefix(name, "gpt"), strings.HasPrefix(name, "o1"), strings.HasPrefix(name, "o3"),
		strings.HasPrefix(name, "codex"):
		return "openai"
	}
	return ""
}

// providerForCard picks the upstream for one request.
//
// A card lists the providers it may use. Within that list the model decides: a request for
// a Claude model goes to an anthropic provider even when an OpenAI key is listed first,
// because "use my two keys" means "whatever this model needs", not "always the first one".
// The first listed provider is the fallback when no kind matches, so a card with one key
// needs no configuration at all.
func providerForCard(cfg settings.Settings, card settings.Card, model string) (settings.Provider, error) {
	candidates, err := candidatesForCard(cfg, card, model)
	if err != nil {
		return settings.Provider{}, err
	}
	return candidates[0], nil
}

// candidatesForCard is every connection that can answer this request, in the order worth
// trying.
//
// Two Claude Max seats are two connections, and the second one only earns its place if a
// rate-limited first attempt is allowed to become a second attempt. That is the whole reason
// this returns a list: one address per plan, then failover across them.
func candidatesForCard(cfg settings.Settings, card settings.Card, model string) ([]settings.Provider, error) {
	allowed := make(map[string]bool, len(card.Providers))
	for _, id := range card.Providers {
		allowed[id] = true
	}
	var matching, rest []settings.Provider
	kind := kindForModel(model)
	for _, p := range cfg.Providers {
		// A connection turned off is not a candidate: serving from it would make "Disable"
		// a label rather than a switch, and spend a plan the person just paused.
		if p.Disabled {
			continue
		}
		// Limits-only reads a plan; it has no address, so it can never carry a model call.
		if p.LimitsOnly {
			continue
		}
		if len(allowed) > 0 && !allowed[p.ID] {
			continue
		}
		if kind != "" && p.Kind == kind {
			matching = append(matching, p)
			continue
		}
		rest = append(rest, p)
	}
	ordered := append(matching, rest...)
	if len(ordered) == 0 {
		if len(cfg.Providers) == 0 {
			return nil, errors.New("no provider configured")
		}
		return nil, errors.New("every provider is turned off")
	}
	return ordered, nil
}

// retryableStatus is "another connection may well answer this". A quota refusal, a spent
// balance, a provider outage — not a malformed request, which every seat would refuse the
// same way, and not a 401, which means the credential is wrong and the next one would be
// tried for nothing.
func retryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusPaymentRequired,
		http.StatusRequestTimeout, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// errRetried is the sentinel that turns a retryable upstream answer into "ask the next
// connection". It never reaches a caller: ReverseProxy only sees it to unwind the attempt.
var errRetried = errors.New("gateway: another connection can answer this")

// kindForModel maps a model name to the provider kind that serves it. Deliberately small:
// it answers "which of my keys can answer this", not "which is cheapest".
func kindForModel(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "claude"), strings.Contains(m, "anthropic"):
		return "anthropic"
	case strings.Contains(m, "gpt"), strings.Contains(m, "o1"), strings.Contains(m, "o3"),
		strings.Contains(m, "o4"), strings.Contains(m, "davinci"), strings.Contains(m, "embedding"):
		return "openai"
	case strings.Contains(m, "gemini"):
		return "google"
	}
	return ""
}

// proxy builds the reverse proxy. One per call keeps the per-request closures simple; the
// transport is shared so connections are reused.
var (
	transportOnce sync.Once
	sharedClient  *http.Transport
)

func sharedTransport() *http.Transport {
	transportOnce.Do(func() {
		sharedClient = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: upstreamTimeout,
			// Compression is left to the client: transparently decompressing here would
			// mean re-compressing what we forward.
			DisableCompression: true,
		}
	})
	return sharedClient
}

func (s *Server) proxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: sharedTransport(),

		// -1 means "flush after every write", which is what makes SSE arrive as it is
		// produced instead of in one lump when the upstream closes.
		FlushInterval: -1,

		Director: func(req *http.Request) {
			st := stateFrom(req.Context())
			if st == nil {
				return
			}
			base, err := url.Parse(st.provider.BaseURL)
			if err != nil {
				return
			}

			// The caller's path, read before it is replaced: which base it belongs at depends
			// on the shape it is written in.
			incoming := req.URL.Path
			basePath := base.Path
			if st.provider.Kind == "opencode-go" {
				basePath = openCodeBasePath(basePath, incoming)
			}
			req.URL.Scheme = base.Scheme
			req.URL.Host = base.Host
			req.URL.Path = joinPath(basePath, copilotPath(st, incoming))
			req.URL.RawQuery = joinQuery(base.RawQuery, req.URL.RawQuery)

			// The provider authenticates with its own key; ours never leaves this machine.
			// It is read once per request so a rotated key takes effect without a restart.
			//
			// A subscription is the other case: a plan token is refused unless the request
			// also carries what the provider's own CLI sends, so it goes through
			// `oauth.Headers` rather than being pasted into Authorization.
			if st.oauth != nil {
				oauth.Headers(req, *st.oauth)
			} else if isVertexConnection(st.provider.Kind) {
				// A Vertex connection holds a service account file, not a bearer. The token is
				// minted from it and cached, because signing one per request is an RSA
				// signature and a round trip for every call.
				bearer, err := s.vertexBearer(req.Context(), st.provider.ID, st.secret)
				if err != nil {
					// The request still goes out, without a credential: the vendor answers with
					// its own 401, which is a better sentence than a silent local failure.
					req.Header.Del("Authorization")
					return
				}
				req.Header.Set("Authorization", "Bearer "+bearer)
			} else if st.provider.Kind == "anthropic" {
				req.Header.Set("x-api-key", st.secret)
				req.Header.Del("Authorization")
			} else {
				req.Header.Set("Authorization", "Bearer "+st.secret)
			}
			// The OpenCode Go plan refuses every request without a session header, before
			// it even looks at the key: "Request is missing x-opencode-session and cannot be
			// routed efficiently". Its own CLI sends one per session, so the gateway mints a
			// stable one per connection instead of asking the caller for something the plan
			// invented. A caller that sends its own keeps it.
			if st.provider.Kind == "opencode-go" && req.Header.Get("x-opencode-session") == "" {
				req.Header.Set("x-opencode-session", openCodeSession(st.provider.ID))
			}
			// Never forward our own credential upstream.
			req.Header.Del(GatewayHeader)
			req.Header.Set("Accept-Encoding", "identity")
			req.Host = base.Host
		},

		ModifyResponse: func(resp *http.Response) error {
			st := stateFrom(resp.Request.Context())
			if st == nil {
				return nil
			}
			// A subscription's token can look alive (an expiry hours away) and still be one
			// the provider revoked, in which case no refresh is attempted and the panel would
			// keep the row green over a plan that answers nothing. The provider's own 401 is
			// the one signal that cannot be wrong, so it is what the row says from now on.
			if resp.StatusCode == http.StatusUnauthorized && st.oauth != nil && st.provider.ID != "" {
				s.noteNeedsLogin(st.provider.ID, true)
			}
			// Before the retry decision: a refusal carries the window's reset time, and the
			// retried attempt may never come back.
			s.observeQuota(st.provider, resp.Header)

			// A rate-limited or failed attempt is not an answer while another connection is
			// waiting: unwinding here is what lets the request be tried again, because
			// nothing has been copied to the caller yet.
			if st.canRetry && retryableStatus(resp.StatusCode) {
				st.retry = true
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				return errRetried
			}

			// Which seat answered, on the response itself. A bare model id can be served by more
			// than one connection, and until the list carried qualified ids there was no way to
			// tell from a terminal which one spent the tokens. One header answers that without
			// changing the body an agent parses.
			if st.provider.Name != "" {
				sentBy := prefixOf(st.provider)
				if sentBy == "" {
					sentBy = st.provider.Name
				}
				resp.Header.Set(ServedByHeader, sentBy)
				resp.Header.Set(ServedByHeader+"-Name", st.provider.Name)
			}

			st.streamed = strings.HasPrefix(
				strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")

			// Capture the status now: a streaming 200 is the only way to know the request
			// was accepted, and the tap needs it when the stream ends.
			resp.Body = &tapBody{
				next:   resp.Body,
				status: resp.StatusCode,
				state:  st,
			}
			return nil
		},

		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			st := stateFrom(r.Context())
			if st != nil && st.retry {
				// The caller has seen nothing: the attempt was unwound on purpose and the
				// loop in ServeHTTP is about to run the next connection.
				return
			}
			if st != nil {
				// Settle here so an upstream failure is counted as a failed call (status
				// 502) rather than silently dropped, and the reservation is released.
				st.finish(limits.Record{}, http.StatusBadGateway)
			}
			s.log.Printf("upstream error for %s: %v", redactPath(r.URL), err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"message":"upstream request failed"}}`)
		},
	}
}

// tapBody passes bytes through unchanged and settles the request when the body ends. It
// never buffers the stream: the point is to observe, not to collect.
//
// It deliberately does NOT flush. `ReverseProxy` with FlushInterval -1 already flushes after
// every write, inside a mutex that serialises it against the chunk writer. Calling
// http.NewResponseController(w).Flush() from here as well looks like belt and braces and is
// actually a corruption: the extra flush writes chunk framing outside that mutex, and the
// client fails with "invalid byte in chunk length" once the two interleave. Per-chunk
// flushing is the proxy's job and it does it; ours would be a second writer on the same
// connection.
type tapBody struct {
	next   io.ReadCloser
	status int
	state  *requestState
	once   sync.Once
}

func (t *tapBody) Read(p []byte) (int, error) {
	n, err := t.next.Read(p)
	if n > 0 {
		t.state.observe(p[:n])
	}
	if err != nil {
		t.settle()
	}
	return n, err
}

func (t *tapBody) Close() error {
	t.settle()
	return t.next.Close()
}

func (t *tapBody) settle() {
	t.once.Do(func() {
		// Usage is settled when the stream ENDS. A stream cut off halfway still counts what
		// the provider reported before it died.
		t.state.finish(limits.Record{}, t.status)
	})
}

// observe reads usage out of a chunk without buffering it.
//
// Both shapes are recognised from the same bytes: an OpenAI JSON body, an OpenAI SSE
// `data:` frame carrying `usage`, and Anthropic's `message_start` / `message_delta`. Only
// the last value seen wins, because providers repeat totals as the stream progresses.
func (st *requestState) observe(chunk []byte) {
	st.mu.Lock()
	defer st.mu.Unlock()

	// Metadata is read from the wire whether or not bodies are on: a span needs the model
	// and the token counts to be useful at all. Only the text is gated.
	scanUsage(chunk, &st.usage)
	if m := modelFromPayload(chunk); m != "" {
		st.respModel = m
	}

	// Nothing is retained unless the user asked for bodies: an unretained completion cannot
	// be logged, traced by accident, or found in a core dump.
	if st.bodies && len(st.captured) < maxCapturedBody {
		st.captured = append(st.captured, chunk...)
		if len(st.captured) > maxCapturedBody {
			st.captured = st.captured[:maxCapturedBody]
		}
	}
}

// finish settles the request exactly once: usage into the ledger, one span out to Laminar.
// status 0 means "use whatever the response said". A record with no model is a request that
// never reached the provider; it releases the reservation without writing usage.
func (st *requestState) finish(_ limits.Record, status int) {
	st.mu.Lock()
	if st.finished {
		st.mu.Unlock()
		return
	}
	st.finished = true
	u := st.usage
	shape := st.usageShape
	streamed := st.streamed
	respModel := st.respModel
	captured := append([]byte(nil), st.captured...)
	input := append([]byte(nil), st.input...)
	st.mu.Unlock()

	if st.reserve != nil {
		defer st.reserve.Release(limits.Record{})
	}

	if status >= 400 || status == 0 && u.input == 0 && u.output == 0 && len(captured) == 0 {
		// Nothing was served: release and stop. A failed call still gets a span so the
		// failure is visible in the trace UI.
		st.emit(status, u, nil, nil, streamed, respModel)
		return
	}

	tokens, cacheWrite := canonicalUsage(u, shape)
	rec := limits.Record{
		Session:      st.session,
		KeyID:        st.provider.KeyID,
		CardID:       st.card.ID,
		Provider:     st.provider.Kind,
		Model:        firstNonEmpty(respModel, st.reqModel, modelFromPayload(captured)),
		InputTokens:  tokens.Input,
		OutputTokens: tokens.Output,
		CacheRead:    tokens.CacheRead,
		CacheCreate:  cacheWrite,
		Status:       status,
		Streamed:     streamed,
		TraceID:      st.traceID,
	}
	if rec.Model == "" {
		rec.Model = st.provider.Kind
	}
	// Priced at write time, from the cached catalogue, so the number on the page is what the
	// tokens were worth when they were spent. A later price change cannot rewrite it.
	price := requestPrice{}
	if st.price != nil {
		price = st.price(st.provider, rec.Model, tokens)
	}
	rec.CostMicros, rec.Priced = price.Micros, price.Priced

	// The trace shows the same disjoint buckets as the ledger. The translated paths carry
	// caller-facing totals; emit the canonical reading, not those totals.
	canonical := u
	canonical.input = tokens.Input
	canonical.cacheRead = tokens.CacheRead
	canonical.cacheCreate = cacheWrite
	st.reserve.Release(rec)
	st.emit(status, canonical, input, captured, streamed, rec.Model)
}

func (st *requestState) emit(status int, u usage, input, output []byte, streamed bool, respModel string) {
	if st.exporter == nil {
		return
	}
	comp := otlp.Completion{
		Provider:      st.provider.Kind,
		ProviderName:  st.provider.Name,
		ProviderID:    st.provider.ID,
		CardName:      st.card.Name,
		CardID:        st.card.ID,
		RequestModel:  firstNonEmpty(st.reqModel, modelFromPayload(input)),
		ResponseModel: firstNonEmpty(respModel, modelFromPayload(output)),
		InputTokens:   u.input,
		OutputTokens:  u.output,
		CacheRead:     u.cacheRead,
		CacheCreate:   u.cacheCreate,
		Start:         st.start,
		End:           time.Now(),
		Status:        status,
		Streamed:      streamed,
	}
	if st.bodies {
		if len(input) > 0 {
			comp.Input = string(input)
		}
		if len(output) > 0 {
			comp.Output = string(output)
		}
	}
	if st.parentSpanID != "" {
		st.exporter.Enqueue(otlp.BuildChildSpan(comp, st.traceID, st.spanID, st.parentSpanID, st.bodies))
		return
	}
	st.exporter.Enqueue(otlp.BuildSpan(comp, st.traceID, st.spanID, st.bodies))
}

// Redact removes a credential from anything about to be logged. Exported so tests can pin
// it: this is the function that keeps a provider key out of a log file.
func Redact(header http.Header) http.Header {
	out := http.Header{}
	for k, v := range header {
		switch strings.ToLower(k) {
		case "authorization", "x-api-key", "proxy-authorization",
			// The gateway's own header, matched by its constants rather than by a literal:
			// the spelling moved from X-Passy-Gateway-Key to X-Passy-Mi-Gateway-Key, and the
			// literal kept redacting a name nothing sends while the live one reached the log
			// in clear.
			strings.ToLower(GatewayHeader), strings.ToLower(LegacyGatewayHeader):
			out[k] = []string{"[redacted]"}
		default:
			out[k] = v
		}
	}
	return out
}

// redactHeaderLine is the only way headers may reach a log line.
func redactHeaderLine(h http.Header) string {
	clean := Redact(h)
	var b strings.Builder
	for k, v := range clean {
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(strings.Join(v, ", "))
		b.WriteString(" ")
	}
	return strings.TrimSpace(b.String())
}

func redactPath(u *url.URL) string {
	if u == nil {
		return ""
	}
	// Path only: query strings can carry keys in the wild, and no endpoint here needs one.
	return u.Path
}

func activeProvider(cfg settings.Settings) (settings.Provider, error) {
	if len(cfg.Providers) == 0 {
		return settings.Provider{}, errors.New("no provider configured")
	}
	if cfg.ActiveProvider != "" {
		for _, p := range cfg.Providers {
			if p.ID == cfg.ActiveProvider {
				return p, nil
			}
		}
	}
	return cfg.Providers[0], nil
}

// joinPath appends the incoming path to the configured base path without doubling a shared
// prefix: base "https://api.openai.com/v1" plus "/v1/chat/completions" must not become
// "/v1/v1/chat/completions".
func joinPath(basePath, incoming string) string {
	basePath = strings.TrimSuffix(basePath, "/")
	if basePath != "" && strings.HasPrefix(incoming, basePath+"/") {
		return incoming
	}
	if basePath != "" && incoming == basePath {
		return incoming
	}
	// A base that already ends in a version segment and an incoming path that starts with one
	// are the same prefix said twice: base ".../openai/v1" plus "/v1/chat/completions" became
	// ".../openai/v1/v1/chat/completions", which OpenCode Go answers 404 for. The comparison
	// above only catches a base path made entirely of the version, and most are not.
	if last := basePath[strings.LastIndex(basePath, "/")+1:]; isVersionSegment(last) {
		if rest, ok := strings.CutPrefix(incoming, "/"+last); ok && strings.HasPrefix(rest, "/") {
			return basePath + rest
		}
	}
	return basePath + incoming
}

// isVersionSegment matches "v1", "v2", "v4", "v1beta", "v1alpha2": a path segment that names an
// API version, which a doubled join turns into a 404 rather than a clear error.
func isVersionSegment(segment string) bool {
	if len(segment) < 2 || segment[0] != 'v' || segment[1] < '0' || segment[1] > '9' {
		return false
	}
	for _, r := range segment[2:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

func joinQuery(baseQuery, incoming string) string {
	switch {
	case baseQuery == "":
		return incoming
	case incoming == "":
		return baseQuery
	default:
		return baseQuery + "&" + incoming
	}
}

func truncate(b []byte, n int) []byte {
	if len(b) <= n {
		return append([]byte(nil), b...)
	}
	return append([]byte(nil), b[:n]...)
}

// modelFromBody pulls "model" out of a completion request. Best effort: a body that is not
// JSON, or has no model, yields "" and the caller decides what to do about it.
func modelFromBody(body []byte) string { return modelFromPayload(body) }

// withModel replaces the model field of a request body, leaving everything else as it arrived.
func withModel(body []byte, model string) []byte {
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil {
		return body
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return body
	}
	payload["model"] = encoded
	out, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func modelFromPayload(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var probe struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &probe); err == nil && probe.Model != "" {
		return probe.Model
	}
	// Streaming frames are not a single JSON document: look for the last "model":"..."
	// rather than parsing the whole buffer repeatedly.
	const key = `"model":"`
	if i := strings.LastIndex(string(body), key); i >= 0 {
		rest := string(body)[i+len(key):]
		if j := strings.IndexByte(rest, '"'); j > 0 {
			return rest[:j]
		}
	}
	return ""
}

// scanUsage reads token counts out of a chunk of either JSON or SSE.
func scanUsage(chunk []byte, u *usage) {
	text := string(chunk)

	// OpenAI-style totals, also what the final SSE frame carries when usage is requested.
	for _, f := range []struct {
		key string
		set func(int64)
	}{
		{`"prompt_tokens":`, func(v int64) { u.input, u.reported = v, true }},
		// OpenAI nests the cached count under prompt_tokens_details.cached_tokens; the key
		// is unique enough in a usage payload to read directly.
		{`"cached_tokens":`, func(v int64) { u.cacheRead = v }},
		// Anthropic reports both halves of its cache at the top level of usage.
		{`"cache_read_input_tokens":`, func(v int64) { u.cacheRead = v }},
		{`"cache_creation_input_tokens":`, func(v int64) { u.cacheCreate = v }},
		// The Anthropic write can be reported as a total plus its lifetime split. The
		// translated OpenAI shapes spell the same write as cache_write_tokens.
		{`"cache_write_tokens":`, func(v int64) { u.cacheCreate = v }},
		{`"cached_creation_tokens":`, func(v int64) { u.cacheCreate = v }},
		{`"ephemeral_5m_input_tokens":`, func(v int64) { u.cacheCreate5m = v }},
		{`"ephemeral_1h_input_tokens":`, func(v int64) { u.cacheCreate1h = v }},
		// DeepSeek spells the same two numbers its own way, and it is the provider this
		// gateway's own connection reaches most often.
		{`"prompt_cache_hit_tokens":`, func(v int64) { u.cacheRead = v }},
		{`"prompt_cache_miss_tokens":`, func(v int64) { u.cacheMiss = v }},
		{`"input_tokens":`, func(v int64) { u.input, u.reported = v, true }},
		{`"completion_tokens":`, func(v int64) { u.output, u.reported = v, true }},
		{`"output_tokens":`, func(v int64) { u.output, u.reported = v, true }},
	} {
		if v, ok := lastIntAfter(text, f.key); ok {
			f.set(v)
		}
	}
}

// lastIntAfter returns the integer immediately following key, scanning from the end so the
// newest total wins.
func lastIntAfter(text, key string) (int64, bool) {
	i := strings.LastIndex(text, key)
	if i < 0 {
		return 0, false
	}
	rest := text[i+len(key):]
	rest = strings.TrimLeft(rest, " ")
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	var v int64
	for _, c := range rest[:end] {
		v = v*10 + int64(c-'0')
	}
	return v, true
}

var _ = redactHeaderLine // reserved for the verbose path; Redact is what tests pin
