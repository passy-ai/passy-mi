package main

import (
	"bytes"
	"encoding/json"
)

// streamUsage reads the usage block out of a server-sent stream while it is being forwarded.
//
// A streamed reply carries its usage at the end, and holding the stream to read it would
// mean delaying the answer the user is watching. So bytes pass through untouched and a
// small scanner watches them on the way past. It never delays a write: a line is parsed
// only once its terminating newline has already been forwarded.
//
// Both vendor schemas are watched because the same data plane serves both. Values are
// cumulative in both streams — OpenAI repeats the total once at the end, Anthropic sends
// input tokens on message_start and output tokens on message_delta — so the last number
// wins and a missing one keeps what came before. Summing them would double-count.
type streamUsage struct {
	line   []byte
	closed bool // the line grew past any plausible size; stop watching this stream
	usage  tokenUsage
}

// maxStreamLine bounds the scanner. An SSE line is a JSON chunk, so a megabyte is already
// far past a real usage block; beyond it the stream is not something this reader
// understands, and forwarding correctly matters more than accounting.
const maxStreamLine = 1 << 20

// feed watches one block of forwarded bytes.
func (s *streamUsage) feed(chunk []byte) {
	if s.closed {
		return
	}
	for {
		index := bytes.IndexByte(chunk, '\n')
		if index < 0 {
			s.line = append(s.line, chunk...)
			if len(s.line) > maxStreamLine {
				s.closed = true
				s.line = nil
			}
			return
		}
		s.line = append(s.line, chunk[:index]...)
		s.read(bytes.TrimSpace(s.line))
		s.line = s.line[:0]
		chunk = chunk[index+1:]
	}
}

// read parses one complete SSE line. Everything that is not a data line is ignored, and a
// malformed one is skipped: an accounting bug must never break a stream that is working.
func (s *streamUsage) read(line []byte) {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	var doc struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			InputTokens      int64 `json:"input_tokens"`
			OutputTokens     int64 `json:"output_tokens"`
			PromptDetails    struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
		// Anthropic opens its stream with the input count inside the message, before any
		// delta names a usage block of its own.
		Message struct {
			Usage struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return
	}
	s.keep(firstPositive(doc.Usage.PromptTokens, doc.Usage.InputTokens, doc.Message.Usage.InputTokens),
		firstPositive(doc.Usage.CompletionTokens, doc.Usage.OutputTokens, doc.Message.Usage.OutputTokens),
		firstPositive(doc.Usage.PromptDetails.CachedTokens, doc.Usage.CacheReadInputTokens))
}

// keep raises each counter to the value just read. A stream that reports a smaller number
// later — a chunk that only repeats the prompt count — must not erase the total it already
// reported.
func (s *streamUsage) keep(input, output, cached int64) {
	if input > s.usage.Input {
		s.usage.Input = input
	}
	if output > s.usage.Output {
		s.usage.Output = output
	}
	if cached > s.usage.Cached {
		s.usage.Cached = cached
	}
}
