package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	sdk "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	_ "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator/builtin"

	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/oauth"
)

// Codex is the one subscription whose wire is not the API's.
//
// A ChatGPT plan answers on the backend its own CLI uses, and it speaks the Responses schema
// rather than chat completions: the body, the event stream and the model names all differ.
// So a request to a Codex connection is translated out, forwarded, and translated back —
// through CLIProxyAPI's translators, which are the ones already exercised against these
// vendors. We own the execution: the credential, the headers, the ledger row.
//
// Writing that translation ourselves was the alternative. It is four to six days of protocol
// porting with a failure mode that only shows up mid-stream on someone's plan, against a
// proven 16.5 MB dependency. The measurements are in docs/reference/embedding-cliproxyapi.md.

const (
	// codexResponsesPath is where a plan token may send a Responses request.
	codexResponsesPath = "/backend-api/codex/responses"
	// codexOriginator is what the backend expects a plan request to announce. It identifies
	// the client family; it does not change how the request is seen, and we send none of the
	// cloaking headers that do.
	codexOriginator = "codex_cli_rs"
	codexVersion    = "0.162.0"
)

// clientFormat says which schema arrived, by path.
func clientFormat(path string) (sdk.Format, bool) {
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		return sdk.FormatOpenAI, true
	case strings.HasSuffix(path, "/messages"):
		return sdk.FormatClaude, true
	case strings.HasSuffix(path, "/responses"):
		return sdk.FormatOpenAIResponse, true
	}
	return "", false
}

// forwardCodex translates the request into the Responses schema, sends it to the plan's
// backend, and translates the answer back into whatever the caller speaks.
func (s *Server) forwardCodex(w http.ResponseWriter, r *http.Request, st *requestState, body []byte) {

	// Translated answers carry the caller-facing prompt total, even when the
	// caller speaks Claude. Their input therefore includes the cache portion;
	// the raw Anthropic input does not.
	st.usageShape = usageShapeInputIncludesCache
	from, ok := clientFormat(r.URL.Path)
	if !ok {
		http.Error(w, `{"error":{"message":"a Codex connection answers /v1/chat/completions, /v1/messages and /v1/responses"}}`,
			http.StatusNotFound)
		st.finish(limits.Record{}, http.StatusNotFound)
		return
	}

	model := st.reqModel
	stream := streamRequested(body)
	// The backend refuses anything else: {"detail":"Stream must be set to true"}. A caller who
	// does not want to watch a stream still gets one on this hop; we assemble it for them
	// rather than making every non-streaming client speak SSE to reach a plan.
	if from == sdk.FormatOpenAIResponse {
		body = typedResponsesInput(body)
	}
	out := clampCodexLimit(sdk.TranslateRequestByFormatName(from, sdk.FormatCodex, model, body, true))

	ctx := r.Context()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, codexURL(st.provider.BaseURL), bytes.NewReader(out))
	if err != nil {
		http.Error(w, `{"error":{"message":"could not build the upstream request"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	codexHeaders(req, st.oauth)

	res, err := sharedTransport().RoundTrip(req)
	if err != nil {
		s.log.Printf("codex upstream error provider=%s: %v", st.provider.Name, err)
		http.Error(w, `{"error":{"message":"upstream request failed"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	defer res.Body.Close()

	// A refusal is forwarded as it came: the plan's own words ("the model is not supported
	// when using Codex with a ChatGPT account") tell the user what a generic error cannot.
	if res.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		st.finish(limits.Record{}, res.StatusCode)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(payload)
		return
	}

	if !stream {
		events, err := io.ReadAll(io.LimitReader(res.Body, maxRequestBody))
		if err != nil {
			http.Error(w, `{"error":{"message":"could not read the upstream answer"}}`, http.StatusBadGateway)
			st.finish(limits.Record{}, http.StatusBadGateway)
			return
		}
		payload := codexCompleted(events)
		// Only the top-level usage is observed. A completed Response repeats per-item
		// attributions, and those carry their own zeroed token counts — scanning the whole
		// object made the last, inner zero win and billed a served request as free.
		st.observe(codexUsage(payload))
		converted := sdk.TranslateNonStreamByFormatName(ctx, sdk.FormatCodex, from, model, body, out, payload, new(any))
		if len(converted) == 0 {
			converted = collect(from, model, payload, st)
		}
		// Observed after translation on purpose: the ledger counts what this caller's own
		// schema reports as tokens, which is the shape scanUsage knows.
		st.observe(converted)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(converted)
		st.streamed = false
		st.finish(limits.Record{}, http.StatusOK)
		return
	}

	s.streamCodex(w, r, st, from, model, body, out, res)
}

// typedResponsesInput gives every message in a Responses request its "type":"message".
//
// The schema requires it and the translator passes items through as written, so a caller who
// omitted it reached the plan as an untyped object: fine for text, refused once the item
// carried an image, and the refusal arrived as a stream with no completed event, which read
// here as an empty answer.
func typedResponsesInput(body []byte) []byte {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body
	}
	items, ok := doc["input"].([]any)
	if !ok {
		return body
	}
	changed := false
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if _, typed := item["type"]; typed {
			continue
		}
		if _, hasRole := item["role"]; !hasRole {
			continue
		}
		item["type"] = "message"
		changed = true
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// codexCompleted turns the plan's event stream into the one Responses object a non-streaming
// caller asked for.
//
// The last response.completed event carries exactly that object, so the answer is read from
// the plan rather than reassembled from deltas — text, tool calls, reasoning items and usage
// come through as the plan described them.
func codexCompleted(events []byte) []byte {
	var completed []byte
	for _, line := range bytes.Split(events, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(data, &event); err != nil || len(event.Response) == 0 {
			continue
		}
		// A plan stops early for a reason worth keeping: an exhausted output budget ends the
		// answer as `response.incomplete` with partial output, and a refusal ends it as
		// `response.failed` with the error attached. Reading only `completed` threw both away
		// and answered 200 with an empty output, which looks like the request vanished.
		switch event.Type {
		case "response.completed", "response.done", "response.incomplete", "response.failed":
			completed = event.Response
		}
	}
	if len(completed) == 0 {
		return []byte(`{"output":[]}`)
	}
	return completed
}

// codexUsage normalises a Responses payload's usage into the shape the ledger scans.
//
// The payload repeats token counts inside per-item attributions, and those inner counts are
// zero or per-item — so a substring scan for the last "input_tokens" reads a number that is
// not the request's. This reads the top-level usage structurally and hands back one object
// with no nesting, which is also the only shape scanUsage has to understand from this wire.
func codexUsage(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"usage"`)) {
		return payload
	}
	var doc struct {
		Usage struct {
			Input   int64 `json:"input_tokens"`
			Output  int64 `json:"output_tokens"`
			Details struct {
				Cached int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			CacheRead int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return payload
	}
	normalised, err := json.Marshal(map[string]int64{
		"input_tokens":  doc.Usage.Input,
		"output_tokens": doc.Usage.Output,
		"cached_tokens": doc.Usage.Details.Cached + doc.Usage.CacheRead,
	})
	if err != nil {
		return payload
	}
	return normalised
}

// codexMinOutputTokens is the floor the plan enforces on its own schema.
const codexMinOutputTokens = 16

// clampCodexLimit raises a too-small output cap to the plan's minimum.
//
// The Responses schema refuses `max_output_tokens` below 16 with
// "Invalid 'max_output_tokens': integer below minimum value", which is a wire rule and not a
// refusal to serve: a caller asking for 8 tokens asks for "very short", not for an error. The
// clamp only ever raises a value that is already present, so a caller who set no cap still
// gets the plan's default rather than one we invented.
func clampCodexLimit(payload []byte) []byte {
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return payload
	}
	value, present := doc["max_output_tokens"]
	if !present {
		return payload
	}
	limit, ok := value.(float64)
	if !ok || limit >= codexMinOutputTokens {
		return payload
	}
	doc["max_output_tokens"] = codexMinOutputTokens
	raised, err := json.Marshal(doc)
	if err != nil {
		return payload
	}
	return raised
}

// streamCodex relays the plan's event stream as the caller's own schema.
func (s *Server) streamCodex(w http.ResponseWriter, r *http.Request, st *requestState, from sdk.Format, model string, original, converted []byte, res *http.Response) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	st.streamed = true

	ctx := r.Context()
	var param any
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	status := http.StatusOK
	defer func() { st.finish(limits.Record{}, status) }()

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) && len(bytes.TrimSpace(line)) != 0 {
			continue
		}
		frames := sdk.TranslateStreamByFormatName(ctx, sdk.FormatCodex, from, model, original, converted, line, &param)
		for _, frame := range frames {
			// Observed after translation: the translated frame carries the caller's usage
			// shape, which is the one scanUsage reads.
			st.observe(frame)
			if !writeFrame(w, flusher, frame) {
				status = 0
				return
			}
		}
	}
	if err := scanner.Err(); err != nil {
		// The connection died mid-stream. The client sees the stream end; the ledger gets a
		// 502 rather than a silent success, because the answer was incomplete.
		s.log.Printf("codex stream broke provider=%s: %v", st.provider.Name, err)
		status = http.StatusBadGateway
	}
}

// writeFrame emits one translated chunk in the framing its target schema expects.
//
// The translators are not uniform here: an Anthropic frame arrives complete with its
// `event:` line and blank-line terminator, an OpenAI frame arrives as bare JSON, and a
// Responses frame arrives as `data: {...}\n` with no terminator. Normalising in one place
// keeps that inconsistency out of the relay.
func writeFrame(w io.Writer, flusher http.Flusher, frame []byte) bool {
	trimmed := bytes.TrimRight(frame, "\n")
	if len(bytes.TrimSpace(trimmed)) == 0 {
		return true
	}
	switch {
	case bytes.HasPrefix(trimmed, []byte("event:")), bytes.Contains(trimmed, []byte("\n\n")):
		if _, err := w.Write(frame); err != nil {
			return false
		}
		if !bytes.HasSuffix(frame, []byte("\n\n")) {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return false
			}
		}
	case bytes.HasPrefix(trimmed, []byte("data:")):
		if _, err := w.Write(trimmed); err != nil {
			return false
		}
		if _, err := io.WriteString(w, "\n\n"); err != nil {
			return false
		}
	default:
		if _, err := io.WriteString(w, "data: "); err != nil {
			return false
		}
		if _, err := w.Write(trimmed); err != nil {
			return false
		}
		if _, err := io.WriteString(w, "\n\n"); err != nil {
			return false
		}
	}
	if flusher != nil {
		flusher.Flush()
	}
	return true
}

// collect answers a non-streaming caller when the schema has no non-stream translator: it
// reads the plan's event stream and assembles the one object the caller expects.
func collect(from sdk.Format, model string, payload []byte, st *requestState) []byte {

	text, id := codexText(payload)
	if id == "" {
		id = "codex"
	}
	switch from {
	case sdk.FormatClaude:
		return mustJSON(map[string]any{
			"id":          id,
			"type":        "message",
			"role":        "assistant",
			"model":       model,
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": "end_turn",
			"usage": map[string]any{
				"input_tokens":  st.usage.input,
				"output_tokens": st.usage.output,
			},
		})
	default:
		return mustJSON(map[string]any{
			"id":      id,
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   model,
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": text},
			}},
			"usage": map[string]any{
				"prompt_tokens":     st.usage.input,
				"completion_tokens": st.usage.output,
				"total_tokens":      st.usage.input + st.usage.output,
			},
		})
	}
}

// codexText reads the text and id out of a Responses object.
func codexText(payload []byte) (text, id string) {
	var doc struct {
		ID     string `json:"id"`
		Output []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return "", ""
	}
	var b strings.Builder
	for _, out := range doc.Output {
		for _, c := range out.Content {
			if c.Type == "output_text" || c.Text != "" {
				b.WriteString(c.Text)
			}
		}
	}
	return b.String(), doc.ID
}

func mustJSON(v any) []byte {
	encoded, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"error":{"message":"could not encode the answer"}}`)
	}
	return encoded
}

// codexURL is the plan's Responses endpoint, derived from the connection's base URL so a
// test can point it at its own server.
func codexURL(base string) string {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		base = "https://chatgpt.com"
	}
	if strings.HasSuffix(base, "/codex") {
		return base + "/responses"
	}
	if strings.Contains(base, "chatgpt.com") {
		return base + codexResponsesPath
	}
	return base + "/responses"
}

// codexHeaders are what a plan backend requires of the clients it accepts.
func codexHeaders(req *http.Request, credential *oauth.Credential) {
	if credential == nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+credential.Access)
	if credential.AccountID != "" {
		req.Header.Set("chatgpt-account-id", credential.AccountID)
	}
	req.Header.Set("Originator", codexOriginator)
	req.Header.Set("Version", codexVersion)
	req.Header.Set("User-Agent", codexOriginator+"/"+codexVersion)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
}

// streamRequested reads the caller's own stream flag. It defaults to false: a caller that
// did not ask for a stream gets one object, not a sequence of events.
func streamRequested(body []byte) bool {
	var probe struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	return probe.Stream
}
