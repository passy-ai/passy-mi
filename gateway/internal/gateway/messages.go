package gateway

import (
	"encoding/json"
	"strings"
)

// anthropicMessagesPath reports whether a path is served in the Messages schema.
//
// The two routes accept different message shapes, and only one of them has no system role:
// `/v1/chat/completions` allows `{"role":"system"}` inside `messages` and the Messages API does
// not, so the same array is valid on one route and a 400 on the other.
func anthropicMessagesPath(path string) bool {
	trimmed := strings.TrimSuffix(path, "/")
	return strings.HasSuffix(trimmed, "/v1/messages") ||
		strings.HasSuffix(trimmed, "/v1/messages/count_tokens")
}

// instructionRole reports whether a role carries instructions rather than conversation.
//
// `system` is Claude Code's environment block. `developer` is the same idea under the name the
// newer OpenAI shapes gave it, and a client configured to talk to an OpenAI-shaped service will
// send it to whichever route it is pointed at. The Messages schema has neither role, so both
// have to be folded: a 400 that names one of them is the same bug twice.
//
// `tool` is deliberately not here. A tool result is not an instruction: folding its text into
// the prompt would drop the `tool_use_id` that ties it to the call it answers, and the
// conversation would arrive at the model as prose where it expected a result.
func instructionRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system", "developer":
		return true
	default:
		return false
	}
}

// foldSystemTurns moves an instruction turn out of `messages` and into the top-level `system`
// prompt, which is the only place the Messages schema keeps it.
//
// Claude Code sends two turns: the conversation, and a system turn carrying its own
// environment block — working directory, platform, the tools it has. The upstream answers the
// whole request with `400 Invalid discriminator value. Expected 'user' | 'assistant' at
// messages.1.role`, because the schema is a union of those two roles, and the client has no
// flag that turns the block off. So the gateway folds it in rather than dropping it: the same
// text reaches the model, in the order it was written, and the upstream sees a body it accepts.
//
// The caller's own `system` field is kept and the folded text follows it, because a prompt the
// caller wrote outranks an environment block the client added on its behalf. Nothing else in
// the body is touched: every other field is carried through as raw bytes.
//
// A body with no system turn comes back as the same slice, unchanged, so a plain user turn
// reaches the upstream exactly as written.
func foldSystemTurns(body []byte) ([]byte, bool) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return body, false
	}
	rawMessages, ok := payload["messages"]
	if !ok {
		return body, false
	}
	var turns []json.RawMessage
	if err := json.Unmarshal(rawMessages, &turns); err != nil {
		return body, false
	}

	kept := make([]json.RawMessage, 0, len(turns))
	var folded []string
	for _, turn := range turns {
		var envelope struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(turn, &envelope); err != nil {
			kept = append(kept, turn)
			continue
		}
		if !instructionRole(envelope.Role) {
			kept = append(kept, turn)
			continue
		}
		if text := messageText(envelope.Content); text != "" {
			folded = append(folded, text)
		}
	}
	if len(folded) == 0 && len(kept) == len(turns) {
		return body, false
	}
	// A body that was nothing but system turns would become an empty conversation, which every
	// upstream refuses in its own words. Left alone, it is refused the way it is today, and the
	// caller can see what they sent.
	if len(kept) == 0 {
		return body, false
	}

	var merged []string
	if existing := strings.TrimSpace(systemText(payload["system"])); existing != "" {
		merged = append(merged, existing)
	}
	merged = append(merged, folded...)
	if len(merged) > 0 {
		encoded, err := json.Marshal(strings.Join(merged, "\n\n"))
		if err != nil {
			return body, false
		}
		payload["system"] = encoded
	}

	messages, err := json.Marshal(kept)
	if err != nil {
		return body, false
	}
	payload["messages"] = messages

	out, err := json.Marshal(payload)
	if err != nil {
		return body, false
	}
	return out, true
}

// systemText is the text of a top-level `system` field: a string, or the blocks form the
// Messages API also accepts.
func systemText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return messageText(raw)
}

// messageText reads the text out of a content field, in either shape it comes in: a bare
// string, or a list of blocks whose text blocks are the whole text. Anything that is neither
// contributes nothing, and the block's other fields are left to the upstream.
func messageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return plain
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			if text := strings.TrimSpace(block.Text); text != "" {
				parts = append(parts, block.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
