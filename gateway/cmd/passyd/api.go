package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/auth"
	"github.com/mnfst/llm-gateway/internal/provider"
	"github.com/mnfst/llm-gateway/internal/router"
	"github.com/mnfst/llm-gateway/internal/vault"
)

// Core is everything the two planes share.
type Core struct {
	Dir        string
	DataAddr   string
	Vault      vault.SecretStore
	Keys       *auth.Store
	Providers  *provider.Registry
	Refresher  *provider.Refresher
	Dispatcher *router.Dispatcher
	Table      *router.Table
	Gate       *auth.Gate
	Started    time.Time
	Version    string
	Logger     *log.Logger
}

// API is the data plane.
type API struct {
	Core   *Core
	Server *http.Server
}

// maxBody caps a request. A completion request is kilobytes; a megabyte of JSON is somebody
// probing, and reading it into memory is a way to spend the daemon's heap.
const maxBody = 32 << 20

// models answers the OpenAI catalogue shape from what is actually configured: route aliases
// plus every model the registered connections list. There is no invented catalogue, so a model
// that appears here can be served, which is the only useful property of a model list.
func (c *Core) models(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed", "method_not_allowed"))
		return
	}

	type entry struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	// What the presenting key may actually call.
	//
	// This route listed everything the daemon could reach, whatever key asked. A key minted
	// with a model allowlist was enforced on the request path and nowhere else, so the list
	// it was given named models every call would then refuse: `/v1/models` described the
	// machine, not the key. The gate has already resolved the key, so its policy is what
	// decides here too.
	key, _ := auth.KeyFrom(r.Context())

	seen := map[string]entry{}
	for _, route := range c.Table.Routes() {
		if !key.Policy.AllowsModel(route.Alias) {
			continue
		}
		seen[route.Alias] = entry{ID: route.Alias, Object: "model", OwnedBy: "gateway"}
	}
	for _, p := range c.Providers.List() {
		if p.Disabled {
			continue
		}
		for _, model := range p.Models {
			if !key.Policy.AllowsModel(model) {
				continue
			}
			if _, ok := seen[model]; ok {
				continue
			}
			seen[model] = entry{ID: model, Object: "model", OwnedBy: p.ID}
		}
	}

	data := make([]entry, 0, len(seen))
	for _, item := range seen {
		data = append(data, item)
	}
	sort.Slice(data, func(i, j int) bool { return data[i].ID < data[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// infer serves the three completion surfaces by relaying to the first upstream that will take
// the request.
//
// It does not translate between schemas. A request arrives on a surface, and only connections
// that speak that surface are candidates — an Anthropic body sent to an OpenAI endpoint is a
// 400 from the vendor with a message about a field the caller never wrote, which is worse than
// "no connection speaks this protocol".
func (c *Core) infer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("method not allowed", "method_not_allowed"))
		return
	}
	started := time.Now()

	key, ok := auth.KeyFrom(r.Context())
	if !ok {
		// Unreachable behind the gate; failing closed here means a wiring mistake cannot become
		// an anonymous proxy.
		writeJSON(w, http.StatusUnauthorized, errorBody("a virtual key is required", "missing_key"))
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("could not read the request body", "bad_body"))
		return
	}
	var shape struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &shape); err != nil || shape.Model == "" {
		writeJSON(w, http.StatusBadRequest, errorBody(`the request body must be JSON with a "model"`, "bad_body"))
		return
	}

	if err := c.Keys.Admit(key, shape.Model); err != nil {
		writeJSON(w, auth.StatusFor(err), errorBody(err.Error(), codeFor(err)))
		return
	}

	result, err := c.Dispatcher.Do(r.Context(), router.Request{
		Alias:   shape.Model,
		Path:    r.URL.Path,
		Body:    body,
		Headers: r.Header,
		Surface: surface(r.URL.Path),
	})
	if err != nil {
		c.Logger.Printf("%s %s model=%s refused after %d attempt(s): %v", r.Method, r.URL.Path, shape.Model, len(result.Attempts), err)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": map[string]any{
				"message":  "no upstream could serve this request: " + err.Error(),
				"type":     "upstream_error",
				"code":     "no_upstream",
				"attempts": attemptsJSON(result.Attempts),
			},
		})
		return
	}
	defer result.Response.Body.Close()

	copyHeaders(w.Header(), result.Response.Header)
	streaming := shape.Stream || strings.Contains(result.Response.Header.Get("Content-Type"), "text/event-stream")
	w.WriteHeader(result.Response.StatusCode)

	var usage tokenUsage
	if streaming {
		// A streamed reply is forwarded as it arrives, and its usage is read on the way past.
		// Holding the stream until the closing usage block arrives would delay the answer the
		// user is watching, and dropping it would charge every streamed request zero tokens —
		// which is the accounting hole this watcher exists to close.
		flusher, _ := w.(http.Flusher)
		watcher := &streamUsage{}
		buf := make([]byte, 32<<10)
		for {
			n, readErr := result.Response.Body.Read(buf)
			if n > 0 {
				if _, writeErr := w.Write(buf[:n]); writeErr != nil {
					// The client hung up mid-answer. What was forwarded was still served, so
					// the usage the watcher saw is charged the same way.
					break
				}
				watcher.feed(buf[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if readErr != nil {
				break
			}
		}
		usage = watcher.usage
	} else {
		payload, _ := io.ReadAll(io.LimitReader(result.Response.Body, maxBody))
		usage = readUsage(payload)
		_, _ = w.Write(payload)
	}

	cost := result.Provider.Cost(result.Model, usage.Input, usage.Output, usage.Cached)
	if err := c.Keys.Charge(key.Lookup, cost, usage.Input+usage.Output); err != nil {
		c.Logger.Printf("charge key %s: %v", key.Lookup, err)
	}
	c.Logger.Printf("%s %s alias=%s upstream=%s/%s status=%d tokens=%d+%d cost=$%.4f %s",
		r.Method, r.URL.Path, shape.Model, result.Provider.ID, result.Model, result.Response.StatusCode,
		usage.Input, usage.Output, cost, time.Since(started).Round(time.Millisecond))
}

// surface maps a data-plane path to the wire protocol a connection must speak to serve it.
func surface(path string) provider.Protocol {
	switch path {
	case "/v1/messages":
		return provider.ProtocolAnthropic
	case "/v1/chat/completions", "/v1/responses":
		return provider.ProtocolOpenAI
	default:
		return ""
	}
}

type tokenUsage struct {
	Input  int64
	Output int64
	Cached int64
}

// readUsage reads the usage block from a non-streamed reply. Both vendor schemas are accepted
// because the same proxy serves both; a missing or differently shaped block is zero, not an
// error, since the request was already served.
func readUsage(payload []byte) tokenUsage {
	var doc struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			InputTokens      int64 `json:"input_tokens"`
			OutputTokens     int64 `json:"output_tokens"`
			PromptDetails    struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return tokenUsage{}
	}
	usage := tokenUsage{
		Input:  firstPositive(doc.Usage.PromptTokens, doc.Usage.InputTokens),
		Output: firstPositive(doc.Usage.CompletionTokens, doc.Usage.OutputTokens),
		Cached: firstPositive(doc.Usage.PromptDetails.CachedTokens, doc.Usage.CacheReadInputTokens),
	}
	return usage
}

func firstPositive(values ...int64) int64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Keep-Alive", "Transfer-Encoding", "Upgrade", "Content-Length":
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

func errorBody(message, code string) map[string]any {
	return map[string]any{"error": map[string]any{
		"message": message,
		"type":    "invalid_request_error",
		"code":    code,
	}}
}

func codeFor(err error) string {
	switch {
	case errors.Is(err, auth.ErrPaused):
		return "paused"
	case errors.Is(err, auth.ErrModelNotAllowed):
		return "model_not_allowed"
	case errors.Is(err, auth.ErrBudgetExhausted):
		return "budget_exhausted"
	default:
		return "unauthorized"
	}
}

func attemptsJSON(attempts []router.Attempt) []map[string]any {
	out := make([]map[string]any, 0, len(attempts))
	for _, attempt := range attempts {
		out = append(out, map[string]any{
			"provider": attempt.ProviderID,
			"model":    attempt.Model,
			"status":   attempt.Status,
			"error":    attempt.Err,
			"ms":       attempt.Duration.Milliseconds(),
		})
	}
	return out
}
