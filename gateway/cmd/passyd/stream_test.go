package main

import "testing"

// The shape an OpenAI-compatible stream reports: no usage until the last chunk, which
// repeats the whole total.
const openAIStream = "data: {\"choices\":[{\"delta\":{\"content\":\"po\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"ng\"}}]}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n" +
	"data: [DONE]\n\n"

// Anthropic splits the count: input on message_start, output on message_delta.
const anthropicStream = "event: message_start\n" +
	"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":19,\"output_tokens\":1}}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n" +
	"event: message_delta\n" +
	"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":42}}\n\n"

// Criterion: a streamed request must be charged what it cost. Without this the ledger
// records zero for every streaming agent, which is most of them.
func TestStreamUsageCountsOpenAIChunks(t *testing.T) {
	watcher := &streamUsage{}
	watcher.feed([]byte(openAIStream))
	if watcher.usage.Input != 11 || watcher.usage.Output != 7 {
		t.Fatalf("usage = %+v, want 11 in / 7 out", watcher.usage)
	}
}

func TestStreamUsageCountsAnthropicChunks(t *testing.T) {
	watcher := &streamUsage{}
	watcher.feed([]byte(anthropicStream))
	if watcher.usage.Input != 19 || watcher.usage.Output != 42 {
		t.Fatalf("usage = %+v, want 19 in / 42 out", watcher.usage)
	}
}

// Criterion: the scanner must survive a chunk split anywhere, because the proxy reads in
// 32 KiB blocks and a line will not line up with them.
func TestStreamUsageSurvivesSplitReads(t *testing.T) {
	full := openAIStream
	for split := 1; split < len(full); split++ {
		watcher := &streamUsage{}
		watcher.feed([]byte(full[:split]))
		watcher.feed([]byte(full[split:]))
		if watcher.usage.Input != 11 || watcher.usage.Output != 7 {
			t.Fatalf("split at %d: usage = %+v", split, watcher.usage)
		}
	}
}

// Criterion: a later chunk that reports fewer tokens must not lower the total. OpenAI's
// closing chunk repeats the prompt count, so a naive "last value wins" would do exactly
// that on some vendors.
func TestStreamUsageKeepsTheHighestTotal(t *testing.T) {
	watcher := &streamUsage{}
	watcher.feed([]byte("data: {\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7}}\n\n"))
	watcher.feed([]byte("data: {\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":0}}\n\n"))
	if watcher.usage.Output != 7 {
		t.Fatalf("output = %d, want 7", watcher.usage.Output)
	}
}

// Criterion: something that is not a data line is not a usage block.
func TestStreamUsageIgnoresNonDataLines(t *testing.T) {
	watcher := &streamUsage{}
	watcher.feed([]byte("event: message_delta\n: keep-alive\n\n"))
	if watcher.usage.Input != 0 || watcher.usage.Output != 0 {
		t.Fatalf("usage = %+v, want zero", watcher.usage)
	}
}
