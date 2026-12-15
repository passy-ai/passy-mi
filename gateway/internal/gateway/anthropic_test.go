package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// A Claude Code connection in a test: the settings point at a fake Anthropic, and the
// credential is what the browser sign-in stored.
func anthropicHarness(t *testing.T, upstream *httptest.Server) *harness {
	t.Helper()
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Providers = []settings.Provider{{
			ID:      "cl1",
			Name:    "Claude Code",
			Kind:    "anthropic",
			BaseURL: upstream.URL,
			KeyID:   "cred-claude",
			Auth:    "oauth",
			Login:   "claude-code",
			Account: "me@example.com",
		}}
		s.ActiveProvider = "cl1"
	})
	dir := filepath.Join(filepath.Dir(h.store.Path()), "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	credential := `{"kind":"claude-code","access_token":"claude-access","account":"me@example.com"}`
	if err := os.WriteFile(filepath.Join(dir, "cred-claude.json"), []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// An OpenAI-shaped caller lands on an Anthropic connection: the request has to go out as
// a Messages call on /v1/messages, not as an OpenAI call to an Anthropic host.
func TestClaudeAnswersChatCompletionsThroughMessages(t *testing.T) {
	var seenPath string
	var seenHeaders http.Header
	var seenBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer upstream.Close()
	h := anthropicHarness(t, upstream)

	body := `{"model":"claude-sonnet-4-5","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	payload, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(payload), `"content":"ok"`) {
		t.Fatalf("the caller asked in chat completions and did not get an answer: %s", payload)
	}
	if !strings.Contains(string(payload), `"object":"chat.completion"`) {
		t.Fatalf("the answer is not in the caller's shape: %s", payload)
	}

	// The wire, not just the answer: an Anthropic connection is called on its own path.
	if seenPath != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", seenPath)
	}
	if auth := seenHeaders.Get("Authorization"); auth != "Bearer claude-access" {
		t.Fatalf("authorization = %q", auth)
	}
	if version := seenHeaders.Get("anthropic-version"); version == "" {
		t.Fatalf("anthropic-version is missing: %v", seenHeaders)
	}
	if beta := seenHeaders.Get("anthropic-beta"); !strings.Contains(beta, "oauth-2025-04-20") {
		t.Fatalf("anthropic-beta = %q", beta)
	}
	if seenBody["model"] != "claude-sonnet-4-5" {
		t.Fatalf("model = %v, want the caller's model", seenBody["model"])
	}
	if seenBody["system"] == nil {
		t.Fatalf("the system turn did not become a top-level system prompt: %v", seenBody)
	}
	if system, _ := json.Marshal(seenBody["system"]); !strings.Contains(string(system), "x-anthropic-billing-header:") {
		t.Fatalf("a Claude Code plan request went out without the CLI attribution line: %s", system)
	}
	if messages, _ := seenBody["messages"].([]any); len(messages) != 1 {
		t.Fatalf("messages = %v, want the system turn lifted out of the message list", seenBody["messages"])
	}
}

// The same routing for an Anthropic API key, not only a Claude Code login.
func TestAnthropicApiKeyAnswersChatCompletionsThroughMessages(t *testing.T) {
	var seenPath string
	var seenHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer upstream.Close()
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Providers = []settings.Provider{{
			ID:      "cl1",
			Name:    "Anthropic",
			Kind:    "anthropic",
			BaseURL: upstream.URL,
			KeyID:   "k1",
		}}
		s.ActiveProvider = "cl1"
	})

	body := `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	payload, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(payload), `"content":"ok"`) {
		t.Fatalf("the caller did not get an answer: %s", payload)
	}
	if seenPath != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", seenPath)
	}
	if key := seenHeaders.Get("x-api-key"); key != "test-provider-secret" {
		t.Fatalf("x-api-key = %q", key)
	}
	if auth := seenHeaders.Get("Authorization"); auth != "" {
		t.Fatalf("an API key connection sent an Authorization header: %q", auth)
	}
	if version := seenHeaders.Get("anthropic-version"); version == "" {
		t.Fatalf("anthropic-version is missing: %v", seenHeaders)
	}
}

// A streaming OpenAI caller gets OpenAI chunks back out of an Anthropic event stream.
func TestClaudeStreamsAsChatCompletions(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		frames := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, f := range frames {
			_, _ = io.WriteString(w, f)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()
	h := anthropicHarness(t, upstream)

	body := `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],"stream":true}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	payload, _ := io.ReadAll(resp.Body)
	text := string(payload)
	if !strings.Contains(text, "chat.completion.chunk") {
		t.Fatalf("the caller asked in chat completions and did not get chunks: %s", text)
	}
	if !strings.Contains(text, `"content":"ok"`) {
		t.Fatalf("the stream carried no text: %s", text)
	}
}

// The Responses API is the other OpenAI shape an agent may use for the same default path.
func TestClaudeAnswersResponsesThroughMessages(t *testing.T) {
	var seenPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer upstream.Close()
	h := anthropicHarness(t, upstream)

	body := `{"model":"claude-sonnet-4-5","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	resp := h.post(t, "/v1/responses", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	payload, _ := io.ReadAll(resp.Body)
	if seenPath != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", seenPath)
	}
	if !strings.Contains(string(payload), `"output"`) {
		t.Fatalf("the answer is not in the Responses shape: %s", payload)
	}
}
