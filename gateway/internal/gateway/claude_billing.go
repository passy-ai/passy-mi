package gateway

import (
	"encoding/json"
	"strings"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// claudeBillingMark is the line a Claude plan request has to carry inside its system
// prompt. The Claude Code CLI writes it itself. Anthropic's plan endpoint answers a request
// without it with 429 "Error", which reads as an exhausted plan rather than as a request
// the endpoint refused, so the gateway adds it for agents that do not speak Claude Code.
const claudeBillingMark = "x-anthropic-billing-header:"

// withClaudeBilling adds the attribution line to a request bound for a Claude plan. It
// handles both shapes this gateway serves: the Messages API's top-level `system`, and the
// OpenAI-compatible `messages` list where the line becomes the first system turn. A body
// that already carries the line is returned untouched, so Claude Code is left exactly as it
// wrote its request.
func withClaudeBilling(path string, body []byte) []byte {
	if len(body) == 0 || strings.Contains(string(body), claudeBillingMark) {
		return body
	}
	line := oauth.ClaudeBillingLine()

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return body
	}

	switch {
	case anthropicMessagesPath(path):
		current, present := doc["system"]
		if !present || len(current) == 0 || string(current) == "null" {
			raw, err := json.Marshal(line)
			if err != nil {
				return body
			}
			doc["system"] = raw
		} else {
			var text string
			if err := json.Unmarshal(current, &text); err == nil {
				raw, err := json.Marshal(line + "\n" + text)
				if err != nil {
					return body
				}
				doc["system"] = raw
			} else {
				var blocks []json.RawMessage
				if err := json.Unmarshal(current, &blocks); err != nil {
					// A shape this gateway does not know. Leaving the system prompt alone is
					// better than replacing it.
					return body
				}
				header, err := json.Marshal(map[string]string{"type": "text", "text": line})
				if err != nil {
					return body
				}
				doc["system"], err = json.Marshal(append([]json.RawMessage{header}, blocks...))
				if err != nil {
					return body
				}
			}
		}
	case strings.HasSuffix(path, "/chat/completions"):
		var messages []json.RawMessage
		if err := json.Unmarshal(doc["messages"], &messages); err != nil {
			return body
		}
		header, err := json.Marshal(map[string]string{"role": "system", "content": line})
		if err != nil {
			return body
		}
		doc["messages"], err = json.Marshal(append([]json.RawMessage{header}, messages...))
		if err != nil {
			return body
		}
	default:
		return body
	}

	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}
