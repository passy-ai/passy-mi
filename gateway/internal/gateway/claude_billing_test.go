package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

// The Claude plan endpoint answers a request without the CLI's attribution line with 429
// "Error". These tests pin the shapes the gateway adds it to, and that a request that
// already carries it (Claude Code itself) comes back byte for byte.

func billingSystemText(t *testing.T, body string) string {
	t.Helper()
	var doc struct {
		System json.RawMessage `json:"system"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var text string
	if err := json.Unmarshal(doc.System, &text); err == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(doc.System, &blocks); err != nil {
		t.Fatalf("system is neither a string nor blocks: %s", doc.System)
	}
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		parts = append(parts, block.Text)
	}
	return strings.Join(parts, "\n")
}

func TestClaudeBillingMessagesAddsSystem(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	out := withClaudeBilling("/v1/messages", []byte(body))
	if !strings.Contains(string(out), claudeBillingMark) {
		t.Fatalf("no billing line in %s", out)
	}
	if got := billingSystemText(t, string(out)); !strings.HasPrefix(got, claudeBillingMark) {
		t.Fatalf("system = %q, want the billing line first", got)
	}
}

func TestClaudeBillingMessagesKeepsStringSystem(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":16,"system":"You are terse.","messages":[{"role":"user","content":"hi"}]}`
	out := withClaudeBilling("/v1/messages", []byte(body))
	got := billingSystemText(t, string(out))
	if !strings.HasPrefix(got, claudeBillingMark) {
		t.Fatalf("system = %q, want the billing line first", got)
	}
	if !strings.HasSuffix(got, "You are terse.") {
		t.Fatalf("system = %q, the caller's prompt was dropped", got)
	}
}

func TestClaudeBillingMessagesKeepsBlockSystem(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":16,"system":[{"type":"text","text":"You are terse."}],"messages":[{"role":"user","content":"hi"}]}`
	out := withClaudeBilling("/v1/messages", []byte(body))
	var doc struct {
		System []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"system"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.System) != 2 {
		t.Fatalf("blocks = %d, want the header block plus the caller's", len(doc.System))
	}
	if !strings.HasPrefix(doc.System[0].Text, claudeBillingMark) {
		t.Fatalf("first block = %q", doc.System[0].Text)
	}
	if doc.System[1].Text != "You are terse." {
		t.Fatalf("caller's block = %q", doc.System[1].Text)
	}
}

func TestClaudeBillingChatAddsSystemTurn(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	out := withClaudeBilling("/v1/chat/completions", []byte(body))
	var doc struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.Messages) != 2 || doc.Messages[0].Role != "system" {
		t.Fatalf("messages = %+v, want a leading system turn", doc.Messages)
	}
	if !strings.HasPrefix(doc.Messages[0].Content, claudeBillingMark) {
		t.Fatalf("system turn = %q", doc.Messages[0].Content)
	}
	if doc.Messages[1].Role != "user" || doc.Messages[1].Content != "hi" {
		t.Fatalf("caller's turn changed: %+v", doc.Messages[1])
	}
}

func TestClaudeBillingLeavesExistingLineAlone(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":16,"system":"x-anthropic-billing-header: cc_version=2.1.332.b5f; cc_entrypoint=sdk-cli;\nYou are terse.","messages":[{"role":"user","content":"hi"}]}`
	out := withClaudeBilling("/v1/messages", []byte(body))
	if string(out) != body {
		t.Fatalf("a body that already carries the line was rewritten:\n%s", out)
	}
}

func TestClaudeBillingIgnoresOtherBodies(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/v1/messages", "not json"},
		{"/v1/embeddings", `{"model":"x","input":"hi"}`},
		{"/v1/chat/completions", `{"model":"x","max_tokens":1}`},
	} {
		out := withClaudeBilling(tc.path, []byte(tc.body))
		if string(out) != tc.body {
			t.Fatalf("%s %s was rewritten to %s", tc.path, tc.body, out)
		}
	}
}
