package gateway

import (
	"testing"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// The OpenCode Go plan is a key connection with its own address. Without this case a key
// saved on the row stored an empty base URL, which is a connection that authenticates and
// then has nowhere to send the request.
func TestDefaultBaseURLOpenCodeGo(t *testing.T) {
	if got, want := defaultBaseURL("opencode-go"), "https://opencode.ai/inference/go/openai/v1"; got != want {
		t.Fatalf("defaultBaseURL(opencode-go) = %q, want %q", got, want)
	}
}

func TestCopilotPathDropsV1(t *testing.T) {
	// A key connection keeps its path: only Copilot's host has no version segment.
	if got := copilotPath(nil, "/v1/chat/completions"); got != "/v1/chat/completions" {
		t.Fatalf("a non-copilot request must keep its path, got %q", got)
	}
	state := &requestState{oauth: &oauth.Credential{Kind: oauth.Copilot}}
	if got, want := copilotPath(state, "/v1/chat/completions"), "/chat/completions"; got != want {
		t.Fatalf("copilot path = %q, want %q", got, want)
	}
	if got, want := copilotPath(state, "/v1/models"), "/models"; got != want {
		t.Fatalf("copilot models path = %q, want %q", got, want)
	}
}
