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

// priceFor prices a request from the catalogue the providers themselves sent.
//
// This is the number the Models page already shows a person for that row, so the Usage page and
// the limit ring cannot disagree with it. Two shapes arrive from vendors: per-million strings
// ("10"/"50", what Anthropic's list sends) and per-token strings ("0.00001", what Passy sends).
// Reading them with one parser was wrong by six orders of magnitude and marked every
// subscription request unpriced, which is why the panel said "not priced" about a plan whose
// Models row carried a price.
func (s *Server) priceFor(provider settings.Provider, model string, input, output int64) requestPrice {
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
		in := priceOf(entry.Pricing.Input, entry.Pricing.Prompt, true)
		out := priceOf(entry.Pricing.Output, entry.Pricing.Completion, true)
		if in <= 0 || out <= 0 {
			return requestPrice{}
		}
		return requestPrice{
			Micros: tokensToMicros(input, in) + tokensToMicros(output, out),
			Priced: true,
		}
	}
	// A catalogue that has not been read yet (a request can arrive before the first list is
	// cached) falls back to the published table, which is keyed by bare ids and knows the
	// per-million scale.
	return priceRequest(model, input, output)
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
//
// Cache tokens are not folded in: their rate is provider- and model-specific and the catalogue does
// not publish it, so including them at the input rate would invent a price. They are counted in the
// row and reported as unpriced tokens instead.
func priceRequest(model string, input, output int64) requestPrice {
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
	// Per million tokens, in micro-dollars: 1 USD = 1,000,000 micro-dollars, so a price of
	// $3/M is 3 micro-dollars per token.
	// The catalogue fills Input/Output; a plan row read from a vendor list fills Prompt/Completion.
	// Reading only one of the two spelled every subscription model as unpriced at zero.
	in, out := firstPrice(price.Prompt, price.Input), firstPrice(price.Completion, price.Output)
	if in <= 0 || out <= 0 {
		return requestPrice{}
	}
	micros := int64(0)
	micros += tokensToMicros(input, in)
	micros += tokensToMicros(output, out)
	return requestPrice{Micros: micros, Priced: true}
}

// parsePerMillion reads the USD-per-million string the catalogue carries.
func parsePerMillion(value string) float64 {
	var parsed float64
	if _, err := fmt.Sscanf(strings.TrimSpace(value), "%g", &parsed); err != nil {
		return 0
	}
	return parsed
}

// firstPrice is the first published rate of the two spellings, zero when neither carries one.
func firstPrice(values ...string) float64 {
	for _, value := range values {
		if parsed := parsePerMillion(value); parsed > 0 {
			return parsed
		}
	}
	return 0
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
