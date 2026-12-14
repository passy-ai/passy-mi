package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// What a Codex plan may call is answered by the plan, not by us.
//
// The model names a ChatGPT plan serves are not the API's names and not the ones a person
// would guess: a free plan answers with its own set, and the endpoint refuses everything
// else by name. So the catalogue is read from the same models endpoint the CLI asks, and a
// static list would be a list of rejections.
//
// Timed and cached because the panel asks on every render and the answer changes when a
// plan does, not when a page refreshes.

const (
	codexModelsPath   = "/models"
	codexModelsTTL    = 10 * time.Minute
	codexClientHeader = "client_version"
)

type codexModelList struct {
	Models []struct {
		Slug        string `json:"slug"`
		DisplayName string `json:"display_name"`
		Description string `json:"description"`
		// The plan names its context window and what the model accepts, which is exactly the
		// spec the panel wants on the row. Reading only the slug left every Codex row with no
		// context and no vision, including two models whose figures the plan had sent.
		ContextWindow    int      `json:"context_window"`
		MaxContextWindow int      `json:"max_context_window"`
		InputModalities  []string `json:"input_modalities"`
	} `json:"models"`
}

var codexModelCache struct {
	mu      sync.Mutex
	at      time.Time
	keyID   string
	entries []modelEntry
}

// codexModels asks the plan which models it serves, for one connection.
func (s *Server) codexModels(provider settings.Provider, credential oauth.Credential) ([]modelEntry, error) {
	codexModelCache.mu.Lock()
	if codexModelCache.keyID == provider.ID && time.Since(codexModelCache.at) < codexModelsTTL {
		entries := codexModelCache.entries
		codexModelCache.mu.Unlock()
		return entries, nil
	}
	codexModelCache.mu.Unlock()

	url := codexURL(provider.BaseURL) // .../responses
	url = strings.TrimSuffix(url, "/responses") + codexModelsPath + "?" + codexClientHeader + "=" + codexVersion

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+credential.Access)
	if credential.AccountID != "" {
		req.Header.Set("chatgpt-account-id", credential.AccountID)
	}
	req.Header.Set("Originator", codexOriginator)
	req.Header.Set("User-Agent", codexOriginator+"/"+codexVersion)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errNoKey
	}
	var list codexModelList
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		return nil, err
	}
	entries := make([]modelEntry, 0, len(list.Models))
	for _, m := range list.Models {
		if m.Slug == "" {
			continue
		}
		entry := modelEntry{
			ID:      m.Slug,
			Object:  "model",
			OwnedBy: "Codex",
		}
		// The window the model runs with, not the ceiling it can be raised to: the ceiling is a
		// configuration, and a row that quoted it would promise more than the plan gives.
		if m.ContextWindow > 0 {
			entry.ContextWindow = m.ContextWindow
		}
		if len(m.InputModalities) > 0 {
			entry.InputModalities = m.InputModalities
			entry.InputModalitiesC = m.InputModalities
			entry.Architecture = &modelArchitecture{
				InputModalities:  m.InputModalities,
				OutputModalities: []string{"text"},
			}
		}
		entries = append(entries, entry)
	}

	codexModelCache.mu.Lock()
	codexModelCache.at, codexModelCache.keyID, codexModelCache.entries = time.Now(), provider.ID, entries
	codexModelCache.mu.Unlock()
	return entries, nil
}
