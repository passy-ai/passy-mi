package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Criterion: a client that puts a system turn inside `messages` gets an answer, and the text of
// that turn reaches the model.
//
// Claude Code sends its environment block as `messages[1] = {"role":"system", …}` on every
// call, and the Messages schema has no such role, so the upstream answered 400 "Invalid
// discriminator value. Expected 'user' | 'assistant' at messages.1.role". The gateway now folds
// that turn into the top-level prompt.
func TestASystemTurnInsideMessagesReachesTheSystemPrompt(t *testing.T) {
	var mu sync.Mutex
	var seen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"OK"}]}`))
	}))
	defer upstream.Close()

	h := newHarness(t, upstream.URL, nil)
	body := `{"model":"test/anthropic-model","max_tokens":16,` +
		`"messages":[{"role":"user","content":"hi"},` +
		`{"role":"system","content":"# Environment\ncwd: /Users/example"},` +
		`{"role":"user","content":"ok"}]}`

	resp := h.post(t, "/v1/messages", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, readAll(t, resp))
	}

	mu.Lock()
	forwarded := seen
	mu.Unlock()
	if forwarded == "" {
		t.Fatal("the upstream saw nothing")
	}

	var payload struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(forwarded), &payload); err != nil {
		t.Fatalf("forwarded body is not JSON: %v: %s", err, forwarded)
	}

	for index, turn := range payload.Messages {
		if turn.Role == "system" {
			t.Errorf("messages[%d] is still a system turn: %s", index, forwarded)
		}
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("messages = %d, want the two user turns: %s", len(payload.Messages), forwarded)
	}
	if payload.Messages[0].Role != "user" || payload.Messages[1].Role != "user" {
		t.Errorf("roles = %q, %q, want user, user", payload.Messages[0].Role, payload.Messages[1].Role)
	}

	system := messageText(payload.System)
	if !strings.Contains(system, "cwd: /Users/example") {
		t.Errorf("the system prompt lost the folded text: %q", system)
	}
	if !strings.Contains(system, "# Environment") {
		t.Errorf("the system prompt lost the block heading: %q", system)
	}

	// The user turns are untouched, in order.
	if got := messageText(payload.Messages[0].Content); got != "hi" {
		t.Errorf("messages[0] = %q, want hi", got)
	}
	if got := messageText(payload.Messages[1].Content); got != "ok" {
		t.Errorf("messages[1] = %q, want ok", got)
	}
}

// Criterion: the caller's own system prompt is kept, and the folded block follows it.
func TestFoldedTextFollowsTheCallersSystemPrompt(t *testing.T) {
	body := `{"model":"m","system":[{"type":"text","text":"you are terse"}],` +
		`"messages":[{"role":"user","content":"hi"},{"role":"system","content":"cwd: /tmp"}]}`
	folded, changed := foldSystemTurns([]byte(body))
	if !changed {
		t.Fatal("a system turn inside messages was left in place")
	}
	var payload struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(folded, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Messages) != 1 || payload.Messages[0].Role != "user" {
		t.Fatalf("messages = %s, want the single user turn", folded)
	}
	system := messageText(payload.System)
	if !strings.HasPrefix(system, "you are terse") {
		t.Errorf("system = %q, want the caller's prompt first", system)
	}
	if !strings.Contains(system, "cwd: /tmp") {
		t.Errorf("system = %q, want the folded block after it", system)
	}
}

// Criterion: `developer` is the same bug under the name the newer shapes gave it, and a tool
// result is not, because folding one would drop the id that ties it to its call.
func TestDeveloperIsFoldedAndToolResultsAreNot(t *testing.T) {
	folded, changed := foldSystemTurns([]byte(`{"model":"m","messages":[` +
		`{"role":"user","content":"hi"},{"role":"developer","content":"be terse"}]}`))
	if !changed {
		t.Fatal("a developer turn inside messages was left in place")
	}
	var payload struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(folded, &payload); err != nil {
		t.Fatal(err)
	}
	if got := messageText(payload.System); got != "be terse" {
		t.Errorf("system = %q, want the developer text", got)
	}
	if len(payload.Messages) != 1 || payload.Messages[0].Role != "user" {
		t.Errorf("messages = %s, want the single user turn", folded)
	}

	// A tool result stays where it is: its text is not an instruction, and its id is what makes
	// it a result.
	body := `{"model":"m","messages":[{"role":"user","content":"hi"},` +
		`{"role":"tool","content":"a.txt"}]}`
	if out, changed := foldSystemTurns([]byte(body)); changed || string(out) != body {
		t.Errorf("a tool turn was rewritten: %s", out)
	}
}

// Criterion: a body with no system turn is forwarded byte for byte.
//
// Streaming, tool_use / tool_result and image blocks all ride through this function, and a
// rewrite of a body that needed none would be the gateway editing a request it understood.
func TestAPlainMessagesBodyIsForwardedUnchanged(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"cmd":"ls"}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.txt"}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":` +
			`{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}`,
		`{"model":"m","messages":[]}`,
		`not json at all`,
	} {
		folded, changed := foldSystemTurns([]byte(body))
		if changed {
			t.Errorf("rewrote a body with no system turn: %s", body)
		}
		if string(folded) != body {
			t.Errorf("body changed: %s -> %s", body, folded)
		}
	}
}

// Criterion: the OpenAI-shaped route keeps accepting the same array, unchanged.
//
// The two routes differ only here, and folding on both would move the environment block out of
// the position the chat schema gives it.
func TestTheOpenAIRouteIsNotRewritten(t *testing.T) {
	var mu sync.Mutex
	var seen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
	}))
	defer upstream.Close()

	h := newHarness(t, upstream.URL, nil)
	body := `{"model":"test/anthropic-model","max_tokens":16,` +
		`"messages":[{"role":"user","content":"hi"},{"role":"system","content":"be terse"},` +
		`{"role":"user","content":"ok"}]}`

	resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, readAll(t, resp))
	}

	mu.Lock()
	forwarded := seen
	mu.Unlock()
	var payload struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(forwarded), &payload); err != nil {
		t.Fatalf("forwarded body is not JSON: %v", err)
	}
	if len(payload.Messages) != 3 || payload.Messages[1].Role != "system" {
		t.Fatalf("the chat route rewrote the array: %s", forwarded)
	}
}

// Criterion: only the Messages paths are treated as the Messages schema.
func TestOnlyTheMessagesPathsAreAnthropic(t *testing.T) {
	cases := map[string]bool{
		"/v1/messages":              true,
		"/v1/messages/":             true,
		"/v1/messages/count_tokens": true,
		"/v1/chat/completions":      false,
		"/v1/responses":             false,
		"/v1/messages-other":        false,
		"/v1/usage":                 false,
	}
	for path, want := range cases {
		if got := anthropicMessagesPath(path); got != want {
			t.Errorf("anthropicMessagesPath(%q) = %v, want %v", path, got, want)
		}
	}
}
