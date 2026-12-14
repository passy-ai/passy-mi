package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Two logins are routable: Claude Code's speaks the ordinary Anthropic API, and Codex's is
// translated out and back in codex.go. Gemini CLI's is not — it needs its own pair — and
// must refuse to route rather than send a chat-completions body to a host that answers 404.
func TestSubscriptionRoutingFollowsTheWire(t *testing.T) {
	if !routable(settings.Provider{}) {
		t.Fatal("an API-key provider is always routable")
	}
	if !routable(settings.Provider{Auth: "oauth", Login: string(oauth.ClaudeCode)}) {
		t.Fatal("a Claude Code login is routable: it speaks the Anthropic API")
	}
	if !routable(settings.Provider{Auth: "oauth", Login: string(oauth.Codex)}) {
		t.Fatal("a Codex login is routable: its Responses wire is translated in codex.go")
	}
	if routable(settings.Provider{Auth: "oauth", Login: string(oauth.GeminiCLI)}) {
		t.Fatal("a Gemini CLI login must not claim to be routable until its pair lands")
	}
}

// A login's catalogue has no endpoint to ask: what a plan may call is a fact about the CLI,
// so the list is the CLI's own set rather than an empty answer.
func TestSubscriptionCatalogueIsTheCLIsOwnSet(t *testing.T) {
	claude := subscriptionModels("anthropic")
	if len(claude) == 0 {
		t.Fatal("Claude's login should list the models its CLI calls")
	}
	for _, model := range claude {
		if model.Object != "model" || model.OwnedBy != "Claude Code" {
			t.Fatalf("model row is not shaped like a catalogue entry: %+v", model)
		}
	}
	if got := subscriptionModels("nonsense"); got != nil {
		t.Fatalf("an unknown subscription provider has no catalogue, got %+v", got)
	}
}

// Which copy of a login answers, and why it is that one.
//
// This used to be "the CLI always wins". That rule cost a working connection: a Keychain item
// holding a token the provider had revoked made every request 401 while the copy this app had
// refreshed itself still answered. So the stored copy wins while it is fresh, and the CLI's
// login is the fallback for a connection this app has not stored.
func TestTheStoredLoginWinsAndTheCLIIsTheFallback(t *testing.T) {
	newUpstream := func(seen *string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*seen = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
		}))
	}
	// Installed after the harness, not before: the harness points the reader at "no login on
	// this machine" so a test never reads the developer's own ~/.codex/auth.json, and a stub
	// set before it is simply overwritten.
	useCLILogin := func(t *testing.T) {
		t.Helper()
		saved := readCLICredential
		t.Cleanup(func() { readCLICredential = saved })
		readCLICredential = func(oauth.Kind) (oauth.Credential, error) {
			return oauth.Credential{Kind: oauth.Codex, Access: "fresh-from-the-cli"}, nil
		}
		cliCredentials.Range(func(key, _ any) bool { cliCredentials.Delete(key); return true })
	}

	body := `{"model":"gpt-6-luna","messages":[{"role":"user","content":"hi"}],"stream":true}`

	t.Run("stored copy while it is fresh", func(t *testing.T) {
		var seen string
		upstream := newUpstream(&seen)
		defer upstream.Close()
		h := codexHarness(t, upstream)
		useCLILogin(t)

		resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if seen != "Bearer codex-access" {
			t.Fatalf("upstream saw %q: a fresh stored login must outrank the CLI's copy", seen)
		}
	})

	t.Run("CLI login when nothing is stored", func(t *testing.T) {
		var seen string
		upstream := newUpstream(&seen)
		defer upstream.Close()
		h := codexHarness(t, upstream)
		useCLILogin(t)
		if err := os.Remove(filepath.Join(filepath.Dir(h.store.Path()), "credentials", "cred-codex.json")); err != nil {
			t.Fatal(err)
		}

		resp := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if seen != "Bearer fresh-from-the-cli" {
			t.Fatalf("upstream saw %q: with nothing stored the CLI's login is the fallback", seen)
		}
	})
}

// Turning a connection off takes it out of routing and out of the catalogue. Before this was
// a flag, "Disable" in the panel only changed a label: the provider kept serving, so the two
// subscriptions could not be told apart or turned off.
func TestDisablingOneConnectionLeavesTheOther(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"m-1","object":"model"}]}`)
	}))
	defer upstream.Close()

	h := codexHarness(t, upstream)
	if err := h.store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == "cx1" {
				doc.Providers[i].Disabled = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	resp := h.post(t, "/v1/models", "", h.store.GatewayKey())
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(payload), "gpt-reserve") {
		t.Fatalf("a disabled connection still offers its models: %s", payload)
	}

	// A request that named that plan now has nobody to go to, and saying so is better than
	// silently spending the subscription the person just turned off.
	body := `{"model":"gpt-6-luna","messages":[{"role":"user","content":"hi"}]}`
	resp2 := h.post(t, "/v1/chat/completions", body, h.store.GatewayKey())
	defer resp2.Body.Close()
	if resp2.StatusCode == http.StatusOK {
		t.Fatalf("a disabled connection served a request: %d", resp2.StatusCode)
	}
}
