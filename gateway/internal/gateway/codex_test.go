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

// A Codex connection in a test: the settings document points at a fake backend, and the
// credential is the CLI's login, stored where the app stores it.
func codexHarness(t *testing.T, upstream *httptest.Server) *harness {
	t.Helper()
	h := newHarness(t, upstream.URL, func(s *settings.Settings) {
		s.Providers = []settings.Provider{{
			ID:      "cx1",
			Name:    "Codex",
			Kind:    "openai",
			BaseURL: upstream.URL,
			KeyID:   "cred-codex",
			Auth:    "oauth",
			Login:   "codex",
			Account: "test@example.com",
		}}
		s.ActiveProvider = "cx1"
	})
	dir := filepath.Join(filepath.Dir(h.store.Path()), "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	credential := `{"kind":"codex","access_token":"codex-access","account_id":"acct-1"}`
	if err := os.WriteFile(filepath.Join(dir, "cred-codex.json"), []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// The plan's backend answers with Responses events; our caller asked in chat completions.
func TestCodexStreamsAsChatCompletions(t *testing.T) {
	var seenHeaders http.Header
	var seenBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		frames := []string{
			"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-5.1\"}}\n\n",
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n",
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n",
		}
		for _, f := range frames {
			_, _ = io.WriteString(w, f)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()
	h := codexHarness(t, upstream)

	body := `{"model":"gpt-5.1","messages":[{"role":"user","content":"hi"}],"stream":true}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	payload, _ := io.ReadAll(resp.Body)
	text := string(payload)
	if !strings.Contains(text, "chat.completion.chunk") {
		t.Fatalf("the caller asked in chat completions and did not get chunks: %s", text)
	}
	if !strings.Contains(text, `"content":"ok"`) {
		t.Fatalf("the answer text did not survive translation: %s", text)
	}

	// What the plan's backend saw: its own schema, its own headers.
	if got := seenHeaders.Get("Authorization"); got != "Bearer codex-access" {
		t.Fatalf("authorization = %q", got)
	}
	if got := seenHeaders.Get("chatgpt-account-id"); got != "acct-1" {
		t.Fatalf("account header = %q", got)
	}
	if got := seenHeaders.Get("Originator"); got == "" {
		t.Fatal("the plan backend expects an originator")
	}
	if _, ok := seenBody["input"]; !ok {
		t.Fatalf("the upstream body is not in the Responses schema: %v", seenBody)
	}
	if _, ok := seenBody["messages"]; ok {
		t.Fatalf("chat-completions fields leaked upstream: %v", seenBody)
	}
	if seenBody["model"] != "gpt-5.1" {
		t.Fatalf("model = %v", seenBody["model"])
	}

	// And the request is accounted for like any other.
	recent := h.ledger.Recent(1)
	if len(recent) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(recent))
	}
	if recent[0].Provider != "openai" || recent[0].Model == "" || recent[0].Status != http.StatusOK {
		t.Fatalf("ledger row = %+v", recent[0])
	}
	// The plan reports its tokens in the Responses schema; the ledger must count them, not
	// record a served request as free.
	if recent[0].InputTokens == 0 || recent[0].OutputTokens == 0 {
		t.Fatalf("tokens were not counted from the translated wire: %+v", recent[0])
	}
}

// An Anthropic-shaped caller gets Anthropic-shaped frames, event names and all.
func TestCodexAnswersAnthropicClients(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range []string{
			"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-5.1\"}}\n\n",
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n",
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n",
		} {
			_, _ = io.WriteString(w, f)
		}
	}))
	defer upstream.Close()
	h := codexHarness(t, upstream)

	body := `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],"stream":true,"max_tokens":64}`
	resp := h.post(t, "/v1/messages", body, h.store.GatewayKey())
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	text := string(payload)
	if !strings.Contains(text, "event: content_block_delta") {
		t.Fatalf("no Anthropic event framing: %s", text)
	}
	if !strings.Contains(text, `"text":"ok"`) {
		t.Fatalf("no answer text: %s", text)
	}
	if !strings.Contains(text, "message_stop") {
		t.Fatalf("the stream did not terminate: %s", text)
	}
}

// A caller that did not ask for a stream gets one object, assembled from the plan's events —
// because the plan refuses to answer any other way: {"detail":"Stream must be set to true"}.
func TestCodexAnswersWithoutStreaming(t *testing.T) {
	var upstreamStream bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var sent map[string]any
		_ = json.Unmarshal(raw, &sent)
		upstreamStream, _ = sent["stream"].(bool)
		if !upstreamStream {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"detail":"Stream must be set to true"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6-luna\"}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6-luna\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
	}))
	defer upstream.Close()
	h := codexHarness(t, upstream)

	body := `{"model":"gpt-6-luna","messages":[{"role":"user","content":"hi"}]}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, payload)
	}
	if !upstreamStream {
		t.Fatal("the plan was asked for a non-streaming answer, which it refuses")
	}
	var answer struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		t.Fatalf("answer is not JSON: %s", payload)
	}
	if answer.Object != "chat.completion" || len(answer.Choices) == 0 {
		t.Fatalf("answer = %+v", answer)
	}
	if answer.Choices[0].Message.Content != "ok" {
		t.Fatalf("content = %q", answer.Choices[0].Message.Content)
	}
	// A non-streaming caller is still billed: the plan reported its tokens in the event it
	// completed with, and assembling the answer must not drop them.
	if rows := h.ledger.Recent(1); len(rows) != 1 || rows[0].OutputTokens == 0 {
		t.Fatalf("tokens were lost on the assembled path: %+v", rows)
	}
}

// A refusal arrives in the plan's own words: "model not supported" is what tells the user to
// change the model or the plan, and replacing it with a generic 502 hides that.
func TestCodexRefusalIsForwarded(t *testing.T) {
	const detail = "The 'gpt-5.1-codex' model is not supported when using Codex with a ChatGPT account."
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"detail":"`+detail+`","error":{"type":"invalid_request_error","code":"model_not_found"}}`)
	}))
	defer upstream.Close()
	h := codexHarness(t, upstream)

	body := `{"model":"gpt-5.1-codex","messages":[{"role":"user","content":"hi"}],"stream":true}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(string(payload), "not supported when using Codex") {
		t.Fatalf("the plan's own words were replaced: %s", payload)
	}
	// A refusal is not a served request: the ledger must not bill it.
	if rows := h.ledger.Recent(1); len(rows) != 0 {
		t.Fatalf("a refused request was billed: %+v", rows[0])
	}
}

// The framing normaliser is the one place the three schemas' quirks are reconciled.
func TestWriteFrameFraming(t *testing.T) {
	cases := []struct {
		name  string
		frame string
		want  string
	}{
		{"openai bare json", `{"a":1}`, "data: {\"a\":1}\n\n"},
		{"responses with data prefix", "data: {\"a\":1}\n", "data: {\"a\":1}\n\n"},
		{"anthropic complete", "event: x\ndata: {\"a\":1}\n\n", "event: x\ndata: {\"a\":1}\n\n"},
	}
	for _, c := range cases {
		var b strings.Builder
		if !writeFrame(&b, nil, []byte(c.frame)) {
			t.Fatalf("%s: writeFrame refused", c.name)
		}
		if b.String() != c.want {
			t.Fatalf("%s: got %q, want %q", c.name, b.String(), c.want)
		}
	}
}

// A tiny cap is a request for a short answer, not a request to be rejected. The plan's schema
// answers "integer below minimum value" to anything under 16, so the floor is applied rather
// than passed through.
func TestCodexOutputCapIsRaisedToThePlanMinimum(t *testing.T) {
	var seen map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		if limit, _ := seen["max_output_tokens"].(float64); limit < 16 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"detail":"Invalid 'max_output_tokens': integer below minimum value. Expected a value >= 16."}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
	}))
	defer upstream.Close()
	h := codexHarness(t, upstream)

	body := `{"model":"gpt-6-luna","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"stream":true}`
	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("a short answer was refused: %d %s", resp.StatusCode, payload)
	}
	if limit, _ := seen["max_output_tokens"].(float64); limit != 16 {
		t.Fatalf("upstream cap = %v, want 16", seen["max_output_tokens"])
	}
}

// A caller who set no cap must not have one invented for them.
func TestCodexLeavesAnAbsentCapAbsent(t *testing.T) {
	if out := clampCodexLimit([]byte(`{"model":"m","input":[]}`)); strings.Contains(string(out), "max_output_tokens") {
		t.Fatalf("a cap was invented: %s", out)
	}
	if out := clampCodexLimit([]byte(`{"model":"m","max_output_tokens":100}`)); !strings.Contains(string(out), "100") {
		t.Fatalf("a large cap was lowered: %s", out)
	}
}

// A completed Response repeats its usage inside per-item attributions, with zeros. Reading the
// whole object made the last, inner zero win: a served request was recorded as 0 in, 0 out.
func TestCodexReadsTheTopLevelUsage(t *testing.T) {
	payload := []byte(`{"id":"r","usage":{"input_tokens":9,"output_tokens":5,"total_tokens":14,
		"attribution":{"items":{"msg_1":{"input_tokens":0,"output_tokens":0},
		"msg_2":{"input_tokens":7,"output_tokens":0}}}}}`)
	st := &requestState{}
	st.observe(codexUsage(payload))
	if st.usage.input != 9 || st.usage.output != 5 {
		t.Fatalf("usage = %d in, %d out; the top-level totals lost", st.usage.input, st.usage.output)
	}
}

// A payload with no usage at all must not invent one.
func TestCodexUsageWithoutUsageBlock(t *testing.T) {
	payload := []byte(`{"id":"r","output":[]}`)
	if got := string(codexUsage(payload)); got != string(payload) {
		t.Fatalf("codexUsage rewrote a payload without usage: %s", got)
	}
}
