// Package router decides which upstream serves a request, and what to do when it will not.
//
// A model alias is an ordered chain, not a pointer: "claude-sonnet" first tries the plan the
// person already pays for, then a subscription gateway, then a pay-per-use key. The chain is
// walked on the failures that are worth walking — a rate limit, an exhausted quota, a provider
// that is down — and it stops on the ones that are not: a malformed request will be malformed
// everywhere, and retrying it spends the fallback's quota to learn nothing.
//
// Nothing in this package knows a credential. It asks for a token from an interface and hands
// the request to provider.Provider.Apply, which is the only code that writes one onto a
// request — so "the caller's header never reaches an upstream" is one property in one place.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/provider"
)

// Step is one upstream in a chain. Model overrides the name sent upstream, which is how an
// alias maps to a vendor's spelling ("claude-sonnet" → "claude-sonnet-4-5").
type Step struct {
	ProviderID string `json:"provider_id"`
	Model      string `json:"model,omitempty"`
}

// Route is an alias and what it may be served by.
type Route struct {
	Alias string `json:"alias"`
	Chain []Step `json:"chain"`
}

// Table is the alias → chain map. It is in memory because a route is read on every request and
// written by a menu once in a while; persistence belongs to whoever owns the document.
type Table struct {
	mu     sync.RWMutex
	routes map[string]Route
}

// NewTable returns an empty routing table.
func NewTable() *Table {
	return &Table{routes: map[string]Route{}}
}

// Set stores or replaces a route. An empty alias or chain is refused: a route that matches
// nothing is a routing bug that only shows up at request time.
func (t *Table) Set(route Route) error {
	alias := strings.TrimSpace(route.Alias)
	if alias == "" {
		return errors.New("router: a route needs an alias")
	}
	if len(route.Chain) == 0 {
		return fmt.Errorf("router: route %q has no steps", alias)
	}
	for i, step := range route.Chain {
		if strings.TrimSpace(step.ProviderID) == "" {
			return fmt.Errorf("router: route %q step %d has no provider", alias, i+1)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	route.Alias = alias
	route.Chain = slices.Clone(route.Chain)
	t.routes[alias] = route
	return nil
}

// Delete removes a route.
func (t *Table) Delete(alias string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.routes, alias)
}

// Chain returns the steps for an alias. An alias with no route resolves to itself on every
// provider that names it, which is what makes an unrouted model still usable without a
// configuration step.
func (t *Table) Chain(alias string) []Step {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if route, ok := t.routes[alias]; ok {
		return slices.Clone(route.Chain)
	}
	return nil
}

// Routes returns every route, sorted by alias.
func (t *Table) Routes() []Route {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]Route, 0, len(t.routes))
	for _, route := range t.routes {
		out = append(out, route)
	}
	slices.SortFunc(out, func(a, b Route) int { return strings.Compare(a.Alias, b.Alias) })
	return out
}

// Attempt is one upstream try, recorded whether it succeeded or not: a fallback that happened
// is part of what the request cost, and a person debugging a slow reply needs to see it.
type Attempt struct {
	ProviderID string        `json:"provider_id"`
	Model      string        `json:"model"`
	Status     int           `json:"status"`
	Err        string        `json:"error,omitempty"`
	Duration   time.Duration `json:"duration"`
}

// ProviderSource resolves a connection id.
type ProviderSource interface {
	Get(id string) (provider.Provider, error)
}

// TokenSource returns a usable credential for a connection, refreshing it when needed.
type TokenSource interface {
	Token(ctx context.Context, p provider.Provider) (string, error)
}

// Dispatcher walks chains.
type Dispatcher struct {
	Table     *Table
	Providers ProviderSource
	Tokens    TokenSource
	Client    *http.Client
}

// NewDispatcher returns a dispatcher with a sane default client: a proxy request is a
// long-lived stream, so the timeout is per-attempt rather than overall, and the caller's
// context is what actually cancels it.
func NewDispatcher(table *Table, providers ProviderSource, tokens TokenSource) *Dispatcher {
	return &Dispatcher{
		Table:     table,
		Providers: providers,
		Tokens:    tokens,
		Client:    &http.Client{Timeout: 10 * time.Minute},
	}
}

// ErrNoChain is returned when no route exists and no provider serves the model.
var ErrNoChain = errors.New("router: no chain for this model")

// Request is what the data plane hands over: the client's body, path and headers, plus the
// model the caller asked for.
type Request struct {
	Alias   string
	Path    string
	Body    []byte
	Headers http.Header
	// Surface is the protocol the caller spoke. When set, a connection that speaks a
	// different one is skipped rather than handed a body it cannot parse.
	Surface provider.Protocol
}

// Result is the winning response and the trail that led to it.
type Result struct {
	Response *http.Response
	Provider provider.Provider
	Model    string
	Attempts []Attempt
}

// Do sends the request to the first upstream that will take it.
//
// A response body is only ever open in the caller's hands: an attempt that is abandoned is
// drained and closed here, because leaking one holds a connection to a vendor that has already
// answered.
func (d *Dispatcher) Do(ctx context.Context, req Request) (*Result, error) {
	steps, err := d.chainFor(req)
	if err != nil {
		// A Result is always returned, even for a request that never found a chain: the caller
		// reports what was tried, and an empty trail is a valid answer to "why was this refused".
		return &Result{Attempts: []Attempt{}}, err
	}

	attempts := make([]Attempt, 0, len(steps))
	var lastErr error
	for _, step := range steps {
		p, err := d.Providers.Get(step.ProviderID)
		if err != nil {
			attempts = append(attempts, Attempt{ProviderID: step.ProviderID, Model: step.Model, Err: err.Error()})
			lastErr = err
			continue
		}
		if p.Disabled {
			attempts = append(attempts, Attempt{ProviderID: p.ID, Model: step.Model, Status: http.StatusServiceUnavailable, Err: "connection is turned off"})
			lastErr = fmt.Errorf("router: %q is turned off", p.ID)
			continue
		}
		if req.Surface != "" && p.Protocol != req.Surface {
			attempts = append(attempts, Attempt{ProviderID: p.ID, Model: step.Model, Err: fmt.Sprintf("speaks %s, the caller speaks %s", p.Protocol, req.Surface)})
			lastErr = fmt.Errorf("router: %q speaks %s, not %s", p.ID, p.Protocol, req.Surface)
			continue
		}

		model := step.Model
		if model == "" {
			model = req.Alias
		}
		started := time.Now()
		credential, err := d.Tokens.Token(ctx, p)
		if err != nil {
			attempts = append(attempts, Attempt{ProviderID: p.ID, Model: model, Err: err.Error(), Duration: time.Since(started)})
			lastErr = err
			continue
		}

		response, err := d.send(ctx, p, credential, model, req)
		if err != nil {
			attempts = append(attempts, Attempt{ProviderID: p.ID, Model: model, Err: err.Error(), Duration: time.Since(started)})
			lastErr = err
			continue
		}

		attempt := Attempt{ProviderID: p.ID, Model: model, Status: response.StatusCode, Duration: time.Since(started)}
		attempts = append(attempts, attempt)
		if Retryable(response.StatusCode) {
			// The body of a failed attempt is drained (bounded) so the connection can be
			// reused; the caller never sees it, and the next step gets the same request.
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			response.Body.Close()
			lastErr = &UpstreamError{ProviderID: p.ID, Status: response.StatusCode}
			continue
		}

		return &Result{Response: response, Provider: p, Model: model, Attempts: attempts}, nil
	}

	if lastErr == nil {
		lastErr = ErrNoChain
	}
	return &Result{Attempts: attempts}, fmt.Errorf("%w: %v", ErrNoChain, lastErr)
}

// UpstreamError is a provider that answered with something another provider might not.
type UpstreamError struct {
	ProviderID string
	Status     int
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("router: %s answered %d", e.ProviderID, e.Status)
}

// chainFor resolves the alias to steps. A routed alias uses its chain; otherwise every enabled
// provider that lists the model is a candidate, in registry order.
func (d *Dispatcher) chainFor(req Request) ([]Step, error) {
	if chain := d.Table.Chain(req.Alias); len(chain) > 0 {
		return chain, nil
	}
	source, ok := d.Providers.(interface{ List() []provider.Provider })
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoChain, req.Alias)
	}
	var steps []Step
	for _, p := range source.List() {
		if p.Disabled {
			continue
		}
		if len(p.Models) == 0 || slices.Contains(p.Models, req.Alias) {
			steps = append(steps, Step{ProviderID: p.ID})
		}
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrNoChain, req.Alias)
	}
	return steps, nil
}

// Retryable says which upstream statuses are worth another provider's quota.
//
// 429 is the obvious one. 402 and 403 are here because subscription gateways report an
// exhausted window that way, and a plan that is out of requests is exactly the case a fallback
// exists for. 5xx is the provider being down. 4xx other than those is the request itself, and
// repeating it elsewhere spends a second quota to receive the same complaint.
func Retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusRequestTimeout, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// send builds one upstream request. The outbound request carries the provider's credential and
// nothing of the caller's identity: no inbound Authorization, no inbound x-api-key, no cookie.
func (d *Dispatcher) send(ctx context.Context, p provider.Provider, credential, model string, req Request) (*http.Response, error) {
	body := req.Body
	if len(body) > 0 {
		renamed, err := WithModel(body, model)
		if err == nil {
			body = renamed
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint(req.Path), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header = Outbound(req.Headers)
	request.Header.Set("Content-Type", "application/json")
	p.Apply(request, credential)

	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	return client.Do(request)
}

// WithModel rewrites the top-level "model" field of a JSON body. A body that is not JSON is
// returned unchanged: the vendor's own error is more useful than a rewrite failure.
func WithModel(body []byte, model string) ([]byte, error) {
	if model == "" {
		return body, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		// Not this function's business to validate the body: the vendor's error is more useful
		// than a rewrite failure, so the bytes go as they came.
		return body, nil
	}
	current, _ := doc["model"].(string)
	if current == model {
		return body, nil
	}
	doc["model"] = model
	return json.Marshal(doc)
}
