package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// A pasted Claude setup token, for the machine the browser flow cannot reach.
//
// `claude setup-token` prints a long-lived bearer for a Claude subscription. It is not a
// login: there is no refresh behind it, and it must never be sent to the token endpoint.
// The one thing to be careful about is the file it lands in — the pool is for logins other
// tools refresh, and a setup token there would look like a login that can never renew.
func (s *Server) setupToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Token    string `json:"token"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}

	slug := strings.ToLower(strings.TrimSpace(body.Provider))
	if slug == "" {
		slug = "claude"
	}
	kind, ok := browserKindFor(slug)
	if !ok || kind != oauth.ClaudeCode {
		writeDeviceError(w, http.StatusBadRequest,
			"only a Claude subscription can be signed in with a pasted token")
		return
	}

	credential, err := oauth.SetupToken(body.Token)
	if err != nil {
		writeDeviceError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	provider, err := s.storeLogin(ctx, kind, body.Name, credential)
	if err != nil {
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{
		"status":  "done",
		"account": provider.Account,
		"id":      provider.ID,
		"name":    provider.Name,
	}})
}
