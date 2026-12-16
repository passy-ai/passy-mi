package gateway

import (
	"fmt"
	"math"

	"github.com/mnfst/llm-gateway/internal/settings"
	"strconv"
	"strings"
)

// priceRequest is what one completion costs at pay-per-token rates.
//
// The number exists to answer a question a subscription cannot answer itself: a flat fee hides what
// it is worth. It is an equivalent, never a payment, and it is only ever computed from a published
// price. A model with no published price is recorded as unpriced rather than as free, because
// "$0.00" and "we do not know" are different facts about somebody's money.
type requestPrice struct {
	Micros int64
	Priced bool
}

// priceableUsage is the four disjoint token buckets a request's cost is built from.
// CacheWrite is the five-minute write, CacheWrite1h the longer-lived write. Naming the
// buckets before pricing is what keeps a cached prompt from being charged twice.
type priceableUsage struct {
	Input        int64
	Output       int64
	CacheRead    int64
	CacheWrite   int64
	CacheWrite1h int64
}

// priceFor prices a request from the catalogue the providers themselves sent.
//
// This is the number the Models page already shows a person for that row, so the Usage page and
// the limit ring cannot disagree with it. Two shapes arrive from vendors: per-million strings
// ("10"/"50", what Anthropic's list sends) and per-token strings ("0.00001", what Passy sends).
// Reading them with one parser was wrong by six orders of magnitude and marked every
// subscription request unpriced, which is why the panel said "not priced" about a plan whose
// Models row carried a price.
func (s *Server) priceFor(provider settings.Provider, model string, tokens priceableUsage) requestPrice {
	if model == "" {
		return requestPrice{}
	}
	s.cat.mu.Lock()
	entries := s.cat.models
	s.cat.mu.Unlock()
	for _, entry := range entries {
		if !entry.servedBy(provider) {
			continue
		}
		if !sameModel(entry.ID, model) {
			continue
		}
		if entry.Pricing == nil {
			continue
		}
		// The provider's own row is the first source. Cache fields were absent from
		// older catalogues, so a matching OpenRouter row may fill only the missing cache
		// rates without replacing a rate the provider itself published.
		pricing := *entry.Pricing
		if needsCacheRates(&pricing, tokens) {
			if prices := openRouterPrices(); prices != nil {
				if fallback, ok := lookupPrice(prices, model); ok {
					fillCacheRates(&pricing, fallback)
				}
			}
		}
		if price, ok := priceFromRates(&pricing, tokens); ok {
			return price
		}
	}
	// A catalogue that has not been read yet (a request can arrive before the first list is
	// cached) falls back to the published table, which is keyed by bare ids and knows the
	// per-million scale.
	return priceRequest(model, tokens)
}

// needsCacheRates says whether the provider's row is missing a cache rate for a bucket
// this request actually used. Only then is the public catalogue consulted.
func needsCacheRates(pricing *modelPricing, tokens priceableUsage) bool {
	if tokens.CacheRead > 0 && pricing.CacheRead == "" && pricing.InputCacheRead == "" {
		return true
	}
	if tokens.CacheWrite > 0 && pricing.CacheWrite == "" && pricing.InputCacheWrite == "" {
		return true
	}
	if tokens.CacheWrite1h > 0 && pricing.CacheWrite1h == "" && pricing.InputCacheWrite1h == "" {
		return true
	}
	return false
}

func fillCacheRates(dst, src *modelPricing) {
	if dst == nil || src == nil {
		return
	}
	if dst.CacheRead == "" && dst.InputCacheRead == "" {
		dst.CacheRead, dst.InputCacheRead = src.CacheRead, src.InputCacheRead
	}
	if dst.CacheWrite == "" && dst.InputCacheWrite == "" {
		dst.CacheWrite, dst.InputCacheWrite = src.CacheWrite, src.InputCacheWrite
	}
	if dst.CacheWrite1h == "" && dst.InputCacheWrite1h == "" {
		dst.CacheWrite1h, dst.InputCacheWrite1h = src.CacheWrite1h, src.InputCacheWrite1h
	}
}

// priceFromRates prices the four disjoint buckets. A cache bucket with tokens but no
// published cache rate makes the request unpriced rather than quietly charging it at the
// input rate or treating it as free. That distinction is the whole point of showing a
// cache-aware number.
func priceFromRates(pricing *modelPricing, tokens priceableUsage) (requestPrice, bool) {
	if pricing == nil {
		return requestPrice{}, false
	}
	in := priceOf(pricing.Input, pricing.Prompt, true)
	out := priceOf(pricing.Output, pricing.Completion, true)
	if in <= 0 || out <= 0 {
		return requestPrice{}, false
	}
	micros := tokensToMicros(tokens.Input, in) + tokensToMicros(tokens.Output, out)
	if tokens.CacheRead > 0 {
		read := priceOf(pricing.CacheRead, pricing.InputCacheRead, true)
		if read <= 0 {
			return requestPrice{}, false
		}
		micros += tokensToMicros(tokens.CacheRead, read)
	}
	if tokens.CacheWrite > 0 {
		write := priceOf(pricing.CacheWrite, pricing.InputCacheWrite, true)
		if write <= 0 {
			return requestPrice{}, false
		}
		micros += tokensToMicros(tokens.CacheWrite, write)
	}
	if tokens.CacheWrite1h > 0 {
		write := priceOf(pricing.CacheWrite1h, pricing.InputCacheWrite1h, true)
		if write <= 0 {
			return requestPrice{}, false
		}
		micros += tokensToMicros(tokens.CacheWrite1h, write)
	}
	return requestPrice{Micros: micros, Priced: true}, true
}

// priceOf reads one side of a price, normalised to USD per million tokens.
//
// The per-million spelling is a bare number above 1 in every catalogue these vendors publish
// ("10"), the per-token spelling is a fraction ("0.00001"). Both readings are checked in the
// order the vendor used, and the unit is taken from the field that carried it rather than
// guessed from the magnitude: a $0.50 per-million model is a real (free-tier) price and would
// misread as $500,000 per million by magnitude alone.
func priceOf(perMillion, perToken string, _ bool) float64 {
	if value := parsePerMillion(perMillion); value > 0 {
		return value
	}
	if value := parsePerMillion(perToken); value > 0 {
		return value * 1e6
	}
	return 0
}

// sameModel compares the names a vendor lists with the name it answered with.
//
// A provider lists "passy/Mistral-Nemo-Instruct-2407" and answers with
// "mistralai/Mistral-Nemo-Instruct-2407": the bare name is the same model, and the vendor
// prefix is the only difference. Comparing whole strings marked every such request unpriced.
func sameModel(listed, answered string) bool {
	plain := func(name string) string {
		name = strings.ToLower(strings.TrimSpace(name))
		if slash := strings.LastIndex(name, "/"); slash >= 0 {
			name = name[slash+1:]
		}
		return strings.ReplaceAll(name, ".", "-")
	}
	return listed == answered || plain(listed) == plain(answered)
}

func (e modelEntry) servedBy(provider settings.Provider) bool {
	if len(e.Provider) == 0 {
		return true
	}
	for _, ref := range e.Provider {
		if ref.ProviderID == provider.ID || strings.EqualFold(ref.Name, provider.Name) {
			return true
		}
	}
	return false
}

// priceRequest looks the model up in the cached OpenRouter catalogue and returns micro-dollars.
// Cache read and write rates are priced separately. A cache bucket with tokens but no published
// rate makes the request unpriced; it is never folded into input at the input rate.
func priceRequest(model string, tokens priceableUsage) requestPrice {
	if model == "" {
		return requestPrice{}
	}
	prices := openRouterPrices()
	if len(prices) == 0 {
		return requestPrice{}
	}
	price, ok := lookupPrice(prices, model)
	if !ok {
		return requestPrice{}
	}
	if priced, ok := priceFromRates(price, tokens); ok {
		return priced
	}
	return requestPrice{}
}

// parsePerMillion reads the USD-per-million string the catalogue carries.
func parsePerMillion(value string) float64 {
	var parsed float64
	if _, err := fmt.Sscanf(strings.TrimSpace(value), "%g", &parsed); err != nil {
		return 0
	}
	return parsed
}

func tokensToMicros(tokens int64, perMillion float64) int64 {
	if tokens <= 0 || perMillion <= 0 {
		return 0
	}
	// Rounded, not truncated, and never zero for tokens that have a price: a 38-token request
	// on a $0.03/M model is worth 1.14 micro-dollars, and truncation reported it as free. The
	// ledger's unit is a millionth of a dollar, so one micro-dollar is the smallest honest
	// figure above zero.
	micros := int64(math.Round(float64(tokens) * perMillion))
	if micros == 0 {
		return 1
	}
	return micros
}

// lookupPrice finds a model's price, tolerating the spelling differences between an agent's model
// id, ours, and the catalogue's.
func lookupPrice(prices map[string]*modelPricing, model string) (*modelPricing, bool) {
	candidates := []string{
		model,
		strings.ReplaceAll(model, ".", "-"),
		strings.ReplaceAll(model, "/", "-"),
	}
	// A qualified id (`claude-code/claude-sonnet-4-5`) carries a connection alias this catalogue
	// has never heard of; the model is what follows the last slash.
	if index := strings.LastIndex(model, "/"); index >= 0 && index+1 < len(model) {
		bare := model[index+1:]
		candidates = append(candidates, bare, strings.ReplaceAll(bare, ".", "-"))
	}
	// Dated snapshots (`claude-haiku-4-5-20251001`) price as their family when the exact id is
	// absent, and only when the family is unambiguous.
	if index := strings.Index(model, "-20"); index > 0 {
		trimmed := model[:index]
		candidates = append(candidates, trimmed, strings.ReplaceAll(trimmed, ".", "-"))
	}
	for _, candidate := range candidates {
		if price, ok := prices[candidate]; ok && price != nil && !freeOfCharge(price) {
			return price, true
		}
	}
	// Spellings differ by punctuation, not by meaning: the catalogue writes
	// `anthropic/claude-haiku-4.5`, an agent asks for `claude-haiku-4-5`, and a dated snapshot adds
	// eight digits. Comparing with punctuation removed is what lets a subscription's tokens be
	// valued instead of reported as unknown.
	for _, candidate := range candidates {
		want := priceCanon(candidate)
		if want == "" {
			continue
		}
		var family *modelPricing
		familyKey := ""
		for key, price := range prices {
			if price == nil {
				continue
			}
			if freeOfCharge(price) {
				// A `:free` sibling shares the family id and carries zeroes. It must not
				// answer for the paid model, or a known price reads as unknown: gpt-oss-120b
				// priced as its free variant and the row drew no figure at all.
				continue
			}
			have := priceCanon(key)
			if have == want {
				return price, true
			}
			// A dated or size-suffixed snapshot prices as its family, and only when the family
			// is the longest catalogue id that leads it, so `gpt-4` cannot answer for `gpt-4o`.
			if len(have) >= 10 && strings.HasPrefix(want, have) && len(have) > len(familyKey) {
				family, familyKey = price, have
			}
		}
		if family != nil {
			return family, true
		}
	}
	return nil, false
}

// priceCanon reduces a model id to the letters and digits that carry its identity, vendor prefix
// included, so punctuation and its vendor prefix cannot hide a published price.
// freeOfCharge reports a catalogue entry that publishes no rate at all, which is how a
// `:free` variant of a paid model appears.
func freeOfCharge(price *modelPricing) bool {
	rate := func(v string) float64 { f, _ := strconv.ParseFloat(v, 64); return f }
	return rate(price.Prompt) == 0 && rate(price.Completion) == 0 &&
		rate(price.Input) == 0 && rate(price.Output) == 0
}

func priceCanon(id string) string {
	if index := strings.LastIndex(id, "/"); index >= 0 {
		id = id[index+1:]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
