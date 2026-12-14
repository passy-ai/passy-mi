package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// Signing in when this Mac has never signed in.
//
// Two cases, and neither one is a CLI: the credential is already here (the CLI's own store,
// or the shared `~/.cli-proxy-api` pool another tool wrote), or it is not, and the gateway
// opens a consent page and catches the redirect on loopback. This file used to hand the
// second case to `claude auth login` and, for Claude, to a Terminal window running a script
// we wrote. That produced a second unmanaged login nobody could read, and on this Mac it did
// not even do that.

// cliName is the command a person types, used only in the sentence that says a provider has
// no sign-in this panel can start.
var cliName = map[oauth.Kind]string{
	oauth.ClaudeCode: "claude",
	oauth.Codex:      "codex",
	oauth.GeminiCLI:  "gemini",
}

// alive asks the provider whether a stored login still answers. A variable so a test can
// answer without a network, exactly as loginProbe is.
var alive = oauth.Alive

// beginLogin is POST /v1/providers/oauth/login: use the login this machine has, or create one.
//
// It answers the same shape as the import route, so the panel has one path to render: the
// credential is read once it exists, whether it already existed or a browser just created it.
func (s *Server) beginLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Login    string `json:"login"`
		Name     string `json:"name"`
		// Another says "I know this Mac is signed in; I want a different account on the same
		// plan". It skips the import-if-present shortcut and waits for a credential that is
		// not the one already here.
		Another bool `json:"another"`
	}
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}
	slug := strings.ToLower(strings.TrimSpace(body.Provider))
	kind, ok := subscriptionKindFor(slug)
	if !ok {
		// Plans whose only door is a consent page have no CLI to import from, so they are
		// not in subscriptionKinds; the browser table knows them.
		kind, ok = browserKindFor(slug)
	}
	if explicit := strings.TrimSpace(body.Login); explicit != "" {
		kind, ok = oauth.Kind(explicit), true
	}
	if !ok {
		// A plan whose sign-in is a device code (Copilot, Grok, Kimi, Meta) has no consent
		// page, so it is in neither table above. This endpoint used to answer "unknown
		// subscription provider" for those, which is what a press on Copilot's Login read as
		// a broken install rather than a code to type.
		if _, isDevice := deviceKindFor(slug); isDevice {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			s.startDevice(w, r)
			return
		}
		http.Error(w, `{"error":{"message":"unknown subscription provider"}}`, http.StatusBadRequest)
		return
	}

	// The login this machine already has. Read from the CLI's own store, then from the
	// shared pool, so a Mac signed in through CLIProxyAPI, Magpie or Quotio does not have to
	// sign in again here. `another` skips the shortcut: the person is asking for a second
	// account on the same plan, and the one that is here is the one being replaced.
	if !body.Another {
		// Importing is only as good as the credential being imported. A revoked login sits in
		// the pool with an expiry hours away, so importing it made the press read as a
		// success and the plan go on failing; asking the provider first is what turns that
		// press into a consent page that actually fixes it.
		if current, err := loginProbe(kind); err == nil && alive(r.Context(), current) {
			s.writeImport(w, r.Context(), kind, body.Name, current, nil)
			return
		}
		if pooled, _, ok := oauth.ReadPoolFor(kind); ok && alive(r.Context(), pooled) {
			s.writeImport(w, r.Context(), kind, body.Name, pooled, nil)
			return
		}
	}

	// Not signed in anywhere on this Mac: a consent page, caught on loopback. The panel gets
	// the URL and a session to poll, because a request that blocks for five minutes cannot
	// draw a cancel button.
	if oauth.BrowserFlowFor(kind) {
		session, err := s.beginBrowserSession(kind, slug, body.Name)
		if err != nil {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"error": map[string]any{
				"message": err.Error(),
				"login":   string(kind),
			}})
			return
		}
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":        "browser",
			"session":       session.ID,
			"provider":      session.Provider,
			"authorize_url": session.Flow.ConsentURL(),
			"paste":         oauth.BrowserNeedsCode(kind),
			"interval":      2,
		}})
		return
	}

	writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": map[string]any{
		"message": "no sign-in a panel can start for this plan. Run `" + cliName[kind] + "` once in a terminal, then come back.",
		"login":   string(kind),
	}})
}

// loginProbe is a variable so a test can watch a credential appear without a real sign-in.
var loginProbe = probeLogin

// probeLogin reads the CLI's credential store directly, past the 30-second cache the request
// path uses: a login that was created a second ago must be seen a second ago.
func probeLogin(kind oauth.Kind) (oauth.Credential, error) {
	credential, err := readCLICredential(kind)
	if err != nil {
		return credential, err
	}
	if credential.Access == "" {
		return credential, oauth.ErrNotFound
	}
	// An expired access token is still usable when there is a refresh token behind it: the
	// request path renews it. One without is a login that will fail on the first call, and
	// importing it would put a green row over a dead credential.
	if !credential.Expires.IsZero() && time.Now().After(credential.Expires) && credential.Refresh == "" {
		return credential, oauth.ErrNotFound
	}
	return credential, nil
}
