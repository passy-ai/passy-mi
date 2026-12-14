package gateway

import (
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
	"time"
)

// The model list is the fact about who serves a model; the model's name is a guess. This
// pins the difference: two connections, one of them sharing a vendor kind with the guess,
// and the model listed only by the other.
func TestCandidatesGoToTheConnectionThatListsTheModel(t *testing.T) {
	claude := settings.Provider{ID: "claude", Kind: "anthropic"}
	antigravity := settings.Provider{ID: "antigravity", Kind: "antigravity"}
	passy := settings.Provider{ID: "passy", Kind: "custom"}
	cfg := settings.Settings{Providers: []settings.Provider{passy, claude, antigravity}}

	srv := New(Config{})
	key := "antigravity,claude,passy"
	srv.cat.kindsKey, srv.cat.kindsAt = key, time.Now()
	srv.cat.kinds = map[string]map[string]bool{
		"claude-opus-4-6-thinking": {"antigravity": true},
		"claude-haiku-4-5":         {"anthropic": true},
	}

	card := settings.Card{}
	ordered, err := srv.candidates(cfg, card, "claude-opus-4-6-thinking")
	if err != nil {
		t.Fatal(err)
	}
	// The name says anthropic, the list says antigravity: the list wins.
	if len(ordered) == 0 || ordered[0].ID != "antigravity" {
		t.Fatalf("first candidate = %q, want antigravity", ordered[0].ID)
	}
	// A model the list does not name keeps the order it had.
	ordered, err = srv.candidates(cfg, card, "something-new")
	if err != nil {
		t.Fatal(err)
	}
	if ordered[0].ID != "passy" {
		t.Fatalf("unknown model went to %q, want the first connection", ordered[0].ID)
	}
}

// A card's list still decides: the catalogue may name a vendor the card does not include.
func TestCandidatesRespectTheCardScope(t *testing.T) {
	claude := settings.Provider{ID: "claude", Kind: "anthropic"}
	passy := settings.Provider{ID: "passy", Kind: "custom"}
	cfg := settings.Settings{Providers: []settings.Provider{passy, claude}}

	srv := New(Config{})
	srv.cat.kindsKey, srv.cat.kindsAt = "passy", time.Now()
	srv.cat.kinds = map[string]map[string]bool{"claude-haiku-4-5": {"anthropic": true}}

	card := settings.Card{Providers: []string{"passy"}}
	ordered, err := srv.candidates(cfg, card, "claude-haiku-4-5")
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range ordered {
		if provider.ID == "claude" {
			t.Fatal("a card scoped to passy reached the claude connection")
		}
	}
}
