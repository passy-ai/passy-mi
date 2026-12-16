package gateway

import (
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: OpenAI and DeepSeek prompt totals include cached input, so the cache subset
// must be removed before the prompt is charged as uncached input.
func TestCanonicalUsageSubtractsCacheFromAInclusivePrompt(t *testing.T) {
	raw := usage{
		input:         1000,
		output:        20,
		cacheRead:     600,
		cacheCreate:   300,
		cacheCreate5m: 300,
		reported:      true,
	}
	tokens, write := canonicalUsage(raw, usageShapeInputIncludesCache)
	if tokens.Input != 100 || tokens.CacheRead != 600 || tokens.CacheWrite != 300 || tokens.CacheWrite1h != 0 {
		t.Fatalf("canonical inclusive = %+v, write=%d", tokens, write)
	}
	if tokens.Output != 20 {
		t.Fatalf("output = %d, want 20", tokens.Output)
	}
}

// Criterion: Anthropic input does not include cache, so it stays as reported while cache
// read and the lifetime split stay separate.
func TestCanonicalUsageKeepsAnthropicInputAndLifetimeSplit(t *testing.T) {
	raw := usage{
		input:         400,
		output:        20,
		cacheRead:     600,
		cacheCreate:   900,
		cacheCreate5m: 200,
		cacheCreate1h: 700,
		reported:      true,
	}
	tokens, write := canonicalUsage(raw, usageShapeInputExcludesCache)
	if tokens.Input != 400 || tokens.CacheRead != 600 || tokens.CacheWrite != 200 || tokens.CacheWrite1h != 700 {
		t.Fatalf("canonical exclusive = %+v, write=%d", tokens, write)
	}
	if write != 900 {
		t.Fatalf("total cache write = %d, want 900", write)
	}
}

// Criterion: cache read and write are charged at their own rates, not at the input rate.
func TestPriceFromRatesBillsAllFiveBuckets(t *testing.T) {
	pricing := &modelPricing{
		Input:        "10",
		Output:       "50",
		CacheRead:    "1",
		CacheWrite:   "12.5",
		CacheWrite1h: "20",
	}
	tokens := priceableUsage{
		Input:        1_000_000,
		Output:       1_000_000,
		CacheRead:    1_000_000,
		CacheWrite:   1_000_000,
		CacheWrite1h: 1_000_000,
	}
	price, ok := priceFromRates(pricing, tokens)
	if !ok {
		t.Fatal("published rates were treated as unpriced")
	}
	want := int64(10_000_000 + 50_000_000 + 1_000_000 + 12_500_000 + 20_000_000)
	if price.Micros != want {
		t.Fatalf("micros = %d, want %d", price.Micros, want)
	}
}

// Criterion: a cache bucket with no published cache rate must not be silently priced at the
// input rate or as zero.
func TestPriceFromRatesRejectsAMissingCacheRate(t *testing.T) {
	pricing := &modelPricing{Input: "10", Output: "50"}
	tokens := priceableUsage{Input: 100, Output: 10, CacheRead: 50}
	if _, ok := priceFromRates(pricing, tokens); ok {
		t.Fatal("a cache read with no cache rate was priced anyway")
	}
}

func TestPriceFromRatesDoesNotNeedCacheRatesWhenNoCacheWasUsed(t *testing.T) {
	pricing := &modelPricing{Input: "10", Output: "50"}
	price, ok := priceFromRates(pricing, priceableUsage{Input: 100, Output: 10})
	if !ok {
		t.Fatal("ordinary input/output was treated as unpriced")
	}
	if price.Micros <= 0 {
		t.Fatalf("micros = %d, want a positive price", price.Micros)
	}
}

// Criterion: the scanner reads the cache write spellings produced by translated OpenAI
// bodies, and keeps the Anthropic lifetime split.
func TestScanUsageReadsCacheWriteSpellings(t *testing.T) {
	var u usage
	scanUsage([]byte(`{"usage":{"prompt_tokens":1000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":600,"cache_write_tokens":300,"cached_creation_tokens":300}}}`), &u)
	tokens, write := canonicalUsage(u, usageShapeInputIncludesCache)
	if tokens.Input != 100 || tokens.CacheRead != 600 || tokens.CacheWrite != 300 || write != 300 {
		t.Fatalf("translated usage = %+v, write=%d", tokens, write)
	}

	u = usage{}
	scanUsage([]byte(`{"usage":{"input_tokens":400,"output_tokens":20,"cache_read_input_tokens":600,"cache_creation_input_tokens":900,"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":700}}}`), &u)
	tokens, write = canonicalUsage(u, usageShapeInputExcludesCache)
	if tokens.Input != 400 || tokens.CacheRead != 600 || tokens.CacheWrite != 200 || tokens.CacheWrite1h != 700 || write != 900 {
		t.Fatalf("anthropic usage = %+v, write=%d", tokens, write)
	}
}

func TestPriceForUsesCacheRatesFromTheServedEntry(t *testing.T) {
	s := &Server{}
	s.cat.models = []modelEntry{{
		ID: "claude-opus-5-5",
		Pricing: &modelPricing{
			Input:        "4",
			Output:       "20",
			CacheRead:    "0.2",
			CacheWrite:   "5",
			CacheWrite1h: "8",
		},
	}}
	provider := settings.Provider{ID: "p1", Name: "Claude Code"}
	tokens := priceableUsage{
		Input:        1_000_000,
		Output:       1_000_000,
		CacheRead:    1_000_000,
		CacheWrite:   1_000_000,
		CacheWrite1h: 1_000_000,
	}
	price := s.priceFor(provider, "claude-opus-5-5", tokens)
	if !price.Priced {
		t.Fatal("cache-aware price was not priced")
	}
	want := int64(4_000_000 + 20_000_000 + 200_000 + 5_000_000 + 8_000_000)
	if price.Micros != want {
		t.Fatalf("micros = %d, want %d", price.Micros, want)
	}
}
