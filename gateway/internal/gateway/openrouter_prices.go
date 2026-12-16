package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Prices for models a plan does not price.
//
// A subscription's own list endpoint carries no prices, so every row read "included" and nothing
// could say what the same tokens would have cost. The vendor's public catalogue is the place
// that number lives, keyed by the same model ids the plan serves: OpenRouter's list is public,
// needs no key, and is the same source Manifest uses for its price table.

const (
	openRouterModelsURL = "https://openrouter.ai/api/v1/models"
	openRouterTTL       = 6 * time.Hour
	openRouterTimeout   = 20 * time.Second
)

type openRouterList struct {
	Data []struct {
		ID      string `json:"id"`
		Pricing struct {
			Prompt            string `json:"prompt"`
			Completion        string `json:"completion"`
			InputCacheRead    string `json:"input_cache_read"`
			InputCacheWrite   string `json:"input_cache_write"`
			InputCacheWrite1h string `json:"input_cache_write_1h"`
		} `json:"pricing"`
	} `json:"data"`
}

var openRouterCache struct {
	mu     sync.Mutex
	at     time.Time
	prices map[string]*modelPricing
}

// openRouterPrices answers per-million prices by bare model id, e.g. "claude-fable-5" -> 10/50.
func openRouterPrices() map[string]*modelPricing {
	openRouterCache.mu.Lock()
	if openRouterCache.prices != nil && time.Since(openRouterCache.at) < openRouterTTL {
		prices := openRouterCache.prices
		openRouterCache.mu.Unlock()
		return prices
	}
	openRouterCache.mu.Unlock()

	client := &http.Client{Timeout: openRouterTimeout}
	resp, err := client.Get(openRouterModelsURL)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil
	}
	var list openRouterList
	if json.Unmarshal(body, &list) != nil {
		return nil
	}
	prices := make(map[string]*modelPricing, len(list.Data))
	for _, model := range list.Data {
		if strings.HasSuffix(model.ID, ":batch") || strings.HasPrefix(model.ID, "~") {
			continue
		}
		bare := model.ID
		if slash := strings.LastIndex(bare, "/"); slash >= 0 {
			bare = bare[slash+1:]
		}
		bare = strings.ReplaceAll(bare, ".", "-")
		input, output := perMillion(model.Pricing.Prompt), perMillion(model.Pricing.Completion)
		if input == "" || output == "" {
			continue
		}
		prices[bare] = &modelPricing{
			Input:        input,
			Output:       output,
			CacheRead:    perMillion(model.Pricing.InputCacheRead),
			CacheWrite:   perMillion(model.Pricing.InputCacheWrite),
			CacheWrite1h: perMillion(model.Pricing.InputCacheWrite1h),
		}
	}
	if len(prices) == 0 {
		return nil
	}
	openRouterCache.mu.Lock()
	openRouterCache.at, openRouterCache.prices = time.Now(), prices
	openRouterCache.mu.Unlock()
	return prices
}

// perMillion turns a per-token price string into per-million, trimmed to what it means.
func perMillion(perToken string) string {
	var value float64
	if _, err := fmt.Sscanf(strings.TrimSpace(perToken), "%g", &value); err != nil || value <= 0 {
		return ""
	}
	million := value * 1e6
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", million), "0"), ".")
}
