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

// An Antigravity connection in a test: the settings point at a fake Cloud Code Assist, and
// the credential is what the browser sign-in stored.
func antigravityHarness(t *testing.T, upstream *httptest.Server) *harness {
	t.Helper()
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Providers = []settings.Provider{{
			ID:      "ag1",
			Name:    "Antigravity",
			Kind:    "google",
			BaseURL: upstream.URL,
			KeyID:   "cred-antigravity",
			Auth:    "oauth",
			Login:   "antigravity",
			Account: "me@example.com",
			Expires: "2099-01-01T00:00:00Z",
		}}
		s.ActiveProvider = "ag1"
	})
	dir := filepath.Join(filepath.Dir(h.store.Path()), "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	credential := `{"kind":"antigravity","access_token":"ag-access","refresh_token":"ag-refresh","expiry":"2099-01-01T00:00:00Z","account":"me@example.com"}`
	if err := os.WriteFile(filepath.Join(dir, "cred-antigravity.json"), []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// The plan answers a Gemini call inside its envelope; our caller asked in chat completions.
func TestAntigravityAnswersChatCompletionsThroughItsEnvelope(t *testing.T) {
	var genBody map[string]any
	var genPath string
	var genHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "loadCodeAssist"):
			_, _ = io.WriteString(w, `{"cloudaicompanionProject":"proj-1"}`)
		case strings.Contains(r.URL.Path, "generateContent"):
			genPath = r.URL.Path
			genHeaders = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &genBody)
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	h := antigravityHarness(t, upstream)

	body := `{"model":"gemini-3-pro-high","messages":[{"role":"user","content":"hi"}]}`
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

	// The wire, not just the answer: a Cloud Code Assist request is a wrapped Gemini call.
	if genPath != "/v1internal:generateContent" {
		t.Fatalf("path = %q, want the generateContent method", genPath)
	}
	if genBody["project"] != "proj-1" {
		t.Fatalf("project = %v, want the one the plan reported", genBody["project"])
	}
	if genBody["model"] != "gemini-3-pro-high" {
		t.Fatalf("model = %v, want the caller's model in the envelope", genBody["model"])
	}
	if genBody["userAgent"] != "antigravity" {
		t.Fatalf("userAgent = %v, want antigravity", genBody["userAgent"])
	}
	if genBody["requestType"] != "agent" {
		t.Fatalf("requestType = %v, want agent", genBody["requestType"])
	}
	if id, _ := genBody["requestId"].(string); id == "" {
		t.Fatalf("requestId is missing: %v", genBody)
	}
	request, _ := genBody["request"].(map[string]any)
	if request == nil || request["contents"] == nil {
		t.Fatalf("the envelope carried no Gemini call: %v", genBody)
	}
	if id, _ := request["sessionId"].(string); id == "" {
		t.Fatalf("request.sessionId is missing: %v", genBody)
	}
	if auth := genHeaders.Get("Authorization"); auth != "Bearer ag-access" {
		t.Fatalf("authorization = %q", auth)
	}
}

// A Claude-shaped caller gets Claude events back, out of a plan that speaks Gemini.
func TestAntigravityStreamsAsClaudeMessages(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			_, _ = io.WriteString(w, `{"cloudaicompanionProject":"proj-1"}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("alt") != "sse" {
			http.Error(w, "the stream needs alt=sse", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		frames := []string{
			`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}}`,
			`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":" there"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}}`,
		}
		for _, frame := range frames {
			_, _ = io.WriteString(w, frame+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()
	h := antigravityHarness(t, upstream)

	body := `{"model":"gemini-3-pro-high","max_tokens":64,"stream":true,` +
		`"messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/messages", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	payload, _ := io.ReadAll(resp.Body)
	text := string(payload)
	for _, want := range []string{"content_block_delta", "hi", " there"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the Claude stream is missing %q: %s", want, text)
		}
	}
}

// A lookup that fails must not refuse the request: the envelope is still sent, and the plan's
// own answer decides whether the call works.
func TestAntigravityForwardsWhenTheProjectLookupFails(t *testing.T) {
	var sawGenerate bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		sawGenerate = true
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}}`)
	}))
	defer upstream.Close()
	h := antigravityHarness(t, upstream)

	body := `{"model":"gemini-3-pro-high","messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !sawGenerate {
		t.Fatalf("status = %d, forwarded = %v", resp.StatusCode, sawGenerate)
	}
}

// The refusal is Google's, not ours: its sentence is what a person can act on.
func TestAntigravityForwardsThePlansRefusal(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"message":"The caller does not have permission"}}`)
	}))
	defer upstream.Close()
	h := antigravityHarness(t, upstream)

	body := `{"model":"gemini-3-pro-high","messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want the plan's own 403", resp.StatusCode)
	}
	if !strings.Contains(string(payload), "does not have permission") {
		t.Fatalf("the plan's words were dropped: %s", payload)
	}
}

// The product host in a connection is what the panel stores; a consumer login generates on
// the daily host. Sending a consumer call to the product host answers 429 "Resource has
// been exhausted", which looks like an emptied plan rather than the wrong endpoint.
func TestAntigravityGenerationUsesTheDailyHost(t *testing.T) {
	cases := map[string]string{
		"https://cloudcode-pa.googleapis.com":       "https://daily-cloudcode-pa.googleapis.com",
		"https://cloudcode-pa.googleapis.com/":      "https://daily-cloudcode-pa.googleapis.com",
		"https://daily-cloudcode-pa.googleapis.com": "https://daily-cloudcode-pa.googleapis.com",
		"":                     "https://daily-cloudcode-pa.googleapis.com",
		"https://example.test": "https://example.test",
	}
	for base, want := range cases {
		if got := antigravityGenerationBase(base); got != want {
			t.Fatalf("antigravityGenerationBase(%q) = %q, want %q", base, got, want)
		}
	}
}

// The model list comes from the plan, not from a table: a caller who pins a model in the panel
// should see the ids this account actually serves.
func TestAntigravityListsTheModelsItsPlanServes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "loadCodeAssist"):
			_, _ = io.WriteString(w, `{"cloudaicompanionProject":"proj-1"}`)
		case strings.Contains(r.URL.Path, "fetchAvailableModels"):
			_, _ = io.WriteString(w, `{"models":{"gemini-3-pro-high":{"displayName":"Gemini 3 Pro (high)"},"claude-sonnet-4-5":{"displayName":"Claude Sonnet 4.5"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	h := antigravityHarness(t, upstream)

	req, err := http.NewRequest(http.MethodGet, h.base+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(GatewayHeader, h.store.GatewayKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	text := string(payload)
	for _, want := range []string{"gemini-3-pro-high", "claude-sonnet-4-5"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the plan's models are missing %q: %s", want, text)
		}
	}
}
