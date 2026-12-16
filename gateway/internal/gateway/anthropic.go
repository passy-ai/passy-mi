package gateway

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"

	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/oauth"
)

// anthropicNeedsTranslation reports whether the caller's path is an OpenAI-shaped request
// that has to become a Messages call. A caller already speaking Messages goes through the
// reverse proxy untouched.
func anthropicNeedsTranslation(path string) bool {
	return strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/responses")
}

// Anthropic answers in Messages, not in chat completions. An agent pointed at the gateway
// sends its usual OpenAI-shaped request to /v1/chat/completions (or /v1/responses); the
// connection it lands on is chosen by model, so this is the branch that turns that request
// into the shape the model's own API expects. It is the same arrangement Codex and
// Antigravity already use: translate, send to the native path, translate the answer back.
//
// A caller that already speaks Messages is left on the reverse proxy, which preserves every
// Anthropic feature and header as it arrived.
func (s *Server) forwardAnthropic(w http.ResponseWriter, r *http.Request, st *requestState, body []byte) {

	// Translated answers carry the caller-facing prompt total, even when the
	// caller speaks Claude. Their input therefore includes the cache portion;
	// the raw Anthropic input does not.
	st.usageShape = usageShapeInputIncludesCache
	from, ok := clientFormat(r.URL.Path)
	if !ok || from == sdk.FormatClaude {
		http.Error(w, `{"error":{"message":"this Anthropic connection answers /v1/chat/completions, /v1/messages and /v1/responses"}}`,
			http.StatusNotFound)
		st.finish(limits.Record{}, http.StatusNotFound)
		return
	}

	model := st.reqModel
	stream := streamRequested(body)
	converted := sdk.TranslateRequestByFormatName(from, sdk.FormatClaude, model, body, stream)
	if len(converted) == 0 {
		http.Error(w, `{"error":{"message":"could not translate the request for this plan"}}`,
			http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	// A Claude Code plan token is refused unless the CLI's attribution line is in the
	// system prompt. The translator puts the caller's system turn at the top level; the
	// same injection the native path gets is applied here so an OpenAI-shaped agent is not
	// told its plan is exhausted.
	if st.oauth != nil && st.provider.Login == string(oauth.ClaudeCode) {
		converted = withClaudeBilling("/v1/messages", converted)
	}

	target, err := url.Parse(st.provider.BaseURL)
	if err != nil || target.Scheme == "" || target.Host == "" {
		http.Error(w, `{"error":{"message":"this Anthropic connection has no usable base URL"}}`,
			http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	target.Path = joinPath(target.Path, "/v1/messages")

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(converted))
	if err != nil {
		http.Error(w, `{"error":{"message":"could not build the upstream request"}}`,
			http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if st.oauth != nil {
		oauth.Headers(req, *st.oauth)
	} else {
		// An Anthropic API key authenticates with x-api-key and must name the API version.
		req.Header.Set("x-api-key", st.secret)
		req.Header.Set("anthropic-version", "2023-06-01")
	}

	res, err := sharedTransport().RoundTrip(req)
	if err != nil {
		s.log.Printf("anthropic upstream error provider=%s: %v", st.provider.Name, err)
		http.Error(w, `{"error":{"message":"upstream request failed"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	defer func() { _ = res.Body.Close() }()

	// A refusal is forwarded as it came: Anthropic's own words ("model not found", "credit
	// balance is too low") tell a person what to change.
	if res.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		st.finish(limits.Record{}, res.StatusCode)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(payload)
		return
	}

	if !stream {
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxRequestBody))
		if err != nil {
			http.Error(w, `{"error":{"message":"could not read the upstream answer"}}`,
				http.StatusBadGateway)
			st.finish(limits.Record{}, http.StatusBadGateway)
			return
		}
		translated := sdk.TranslateNonStreamByFormatName(r.Context(), sdk.FormatClaude, from, model, body, converted, raw, new(any))
		if len(translated) == 0 {
			http.Error(w, `{"error":{"message":"could not translate the upstream answer"}}`,
				http.StatusBadGateway)
			st.finish(limits.Record{}, http.StatusBadGateway)
			return
		}
		st.observe(translated)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(translated)
		st.streamed = false
		st.finish(limits.Record{}, http.StatusOK)
		return
	}

	s.streamAnthropic(w, r, st, from, model, body, converted, res)
}

// streamAnthropic relays Anthropic's event stream as the caller's own schema.
func (s *Server) streamAnthropic(w http.ResponseWriter, r *http.Request, st *requestState, from sdk.Format, model string, original, converted []byte, res *http.Response) {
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
		frames := sdk.TranslateStreamByFormatName(ctx, sdk.FormatClaude, from, model, original, converted, line, &param)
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
		s.log.Printf("anthropic stream broke provider=%s: %v", st.provider.Name, err)
		status = http.StatusBadGateway
	}
}
