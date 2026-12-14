package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// A Claude plan names its models at Anthropic's own list endpoint, the one the CLI reads.
// Asking it is the difference between the plan's set and whatever a table in this repo last
// heard about: the table was eleven models behind and none of its three were being served.

const (
	claudeModelsPath    = "/v1/models"
	claudeAPIVersion    = "2023-06-01"
	claudeOAuthBeta     = "oauth-2025-04-20"
	claudeModelsTTL     = 10 * time.Minute
	claudeModelsPerPage = "100"
)

type claudeModelList struct {
	Data []struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"data"`
	// Pagination, as the endpoint reports it. `limit` alone is a page size and not a total:
	// reading one page and calling it the catalogue is how a plan with more than a page of
	// models would come back short, with nothing in the answer to say so.
	HasMore bool   `json:"has_more"`
	LastID  string `json:"last_id"`
}

var claudeModelCache struct {
	mu      sync.Mutex
	at      time.Time
	keyID   string
	entries []modelEntry
}

func (s *Server) claudeModels(provider settings.Provider, credential oauth.Credential) ([]modelEntry, error) {
	claudeModelCache.mu.Lock()
	if claudeModelCache.keyID == provider.ID && time.Since(claudeModelCache.at) < claudeModelsTTL {
		entries := claudeModelCache.entries
		claudeModelCache.mu.Unlock()
		return entries, nil
	}
	claudeModelCache.mu.Unlock()

	base := strings.TrimSuffix(provider.BaseURL, "/")
	client := &http.Client{Timeout: catalogueTimeout}
	var all []claudeModelList
	after := ""
	for page := 0; page < 20; page++ {
		url := base + claudeModelsPath + "?limit=" + claudeModelsPerPage
		if after != "" {
			url += "&after_id=" + after
		}
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+credential.Access)
		req.Header.Set("anthropic-version", claudeAPIVersion)
		req.Header.Set("anthropic-beta", claudeOAuthBeta)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			return nil, &statusError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
		}
		var pageList claudeModelList
		if err := json.Unmarshal(body, &pageList); err != nil {
			return nil, err
		}
		all = append(all, pageList)
		if !pageList.HasMore || pageList.LastID == "" || pageList.LastID == after {
			break
		}
		after = pageList.LastID
	}
	var list claudeModelList
	for _, pageList := range all {
		list.Data = append(list.Data, pageList.Data...)
		s.log.Printf("claude models: page with %d entries, has_more=%v", len(pageList.Data), pageList.HasMore)
	}
	entries := make([]modelEntry, 0, len(list.Data))
	for _, m := range list.Data {
		if m.ID == "" {
			continue
		}
		entries = append(entries, modelEntry{
			ID:      m.ID,
			Object:  "model",
			OwnedBy: provider.Name,
			Pricing: subscriptionPricing(m.ID),
		})
	}
	if len(entries) == 0 {
		return nil, nil
	}
	claudeModelCache.mu.Lock()
	claudeModelCache.at, claudeModelCache.keyID, claudeModelCache.entries = time.Now(), provider.ID, entries
	claudeModelCache.mu.Unlock()
	return entries, nil
}
