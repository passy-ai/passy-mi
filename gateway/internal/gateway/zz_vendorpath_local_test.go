package gateway

import (
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: an id the gateway advertises routes. Command Code lists models under their own
// vendor path (`MiniMaxAI/MiniMax-M2.5`, `Qwen/Qwen3.6-Plus`), and the slash rule read the
// first segment as the name of a seat, so the gateway answered "no connection named MiniMaxAI
// serves MiniMax-M2.5" for an id it had just put in /v1/models.
func TestAVendorPathRoutesOnTheWholeID(t *testing.T) {
	commandcode := settings.Provider{ID: "commandcode", Kind: "commandcode", Name: "CcDemo", BaseURL: "http://example.invalid"}
	claude := settings.Provider{ID: "claude", Kind: "anthropic", Name: "Claude Code", BaseURL: "http://example.invalid"}
	cfg := settings.Settings{Providers: []settings.Provider{claude, commandcode}}

	srv := New(Config{})
	srv.cat.kindsKey, srv.cat.kindsAt = "claude,commandcode", time.Now()
	srv.cat.kinds = map[string]map[string]bool{
		"MiniMaxAI/MiniMax-M2.5": {"commandcode": true},
		"Qwen/Qwen3.6-Plus":      {"commandcode": true},
	}

	card := settings.Card{}
	for _, id := range []string{"MiniMaxAI/MiniMax-M2.5", "Qwen/Qwen3.6-Plus"} {
		served := srv.servesThisModel(cfg, card, id)
		if len(served) != 1 || served[0].ID != "commandcode" {
			t.Fatalf("%s served by %+v, want the connection that lists it", id, served)
		}
	}

	// A prefix that really is a connection name still routes to that connection, and a model
	// the catalogue does not name is still unknown: this must not become a catch-all.
	if served := srv.servesThisModel(cfg, card, "not-listed/anything"); served != nil {
		t.Fatalf("an unlisted id got %+v, want nothing", served)
	}
}
