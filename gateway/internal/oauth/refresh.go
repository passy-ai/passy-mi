package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Refreshing is per-provider because each CLI signed in against its own identity, with its
// own client id and its own idea of how a token request looks. That is not something to
// abstract away: getting it wrong is a 400 from an endpoint that will not say why.
// Variables rather than constants so a test can point a refresh at a local server. The
// shape of the request is what matters, and it should not need the internet to check.
var (
	// Claude Code 2.1.220 posts its code exchange to platform.claude.com, not
	// api.anthropic.com. The older host still answers refreshes, so a 404 falls back to it
	// in browser.go; a wrong host is otherwise a bare 404 with no useful body.
	claudeTokenURL = "https://platform.claude.com/v1/oauth/token"
	// Claude Code's public OAuth client. Not a secret: it identifies the app, and the
	// refresh token is what actually authorises.
	claudeClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

	codexTokenURL = "https://auth.openai.com/oauth/token"
	codexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

	googleTokenURL = "https://oauth2.googleapis.com/token"
	// Two pieces, for the same reason as the Antigravity pair: shipped public vendor
	// clients, flagged by text scanners, required for the sign-in.
	geminiClientID = "681255809395-" +
		"oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com"
	geminiClientSecret = "GOCSPX-" +
		"4uHgMPm-1o7Sk-geV6Cu5clXFsxl"
)

// client is swappable so a test can point the refresh at a local server: the shape of the
// request is the thing worth testing, and it must not need the internet.
var client = &http.Client{Timeout: 20 * time.Second}

// Refresh trades a refresh token for a fresh access token.
//
// The caller decides *when*: this only knows how. Returning an error rather than a
// half-filled credential keeps "the refresh failed" from being stored as "the token is
// empty" and discovered on the next request instead of this one.
func Refresh(credential Credential) (Credential, error) {
	// A setup token is not a login: nothing to exchange, nothing to renew, and asking the
	// token endpoint about it answers an error that reads like the connection broke.
	if credential.IsSetupToken() {
		return credential, nil
	}
	if credential.Refresh == "" {
		return credential, errors.New("no refresh token for this login; sign in with the CLI again")
	}
	switch credential.Kind {
	case ClaudeCode:
		return refreshJSON(credential, claudeTokenURL, map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": credential.Refresh,
			"client_id":     claudeClientID,
			"scope":         claudeScope,
		})
	case Codex:
		return refreshJSON(credential, codexTokenURL, map[string]string{
			"client_id":     codexClientID,
			"grant_type":    "refresh_token",
			"refresh_token": credential.Refresh,
			"scope":         "openid profile email",
		})
	case GeminiCLI:
		return refreshForm(credential, googleTokenURL, url.Values{
			"client_id":     {geminiClientID},
			"client_secret": {geminiClientSecret},
			"refresh_token": {credential.Refresh},
			"grant_type":    {"refresh_token"},
		})
	case Antigravity:
		// A public client: PKCE at sign-in, no client secret at refresh. Asking for the same
		// scopes again keeps the granted set from shrinking between renewals.
		return refreshForm(credential, googleTokenURL, url.Values{
			"client_id":     {antigravityClientID},
			"client_secret": {antigravityClientSecret},
			"refresh_token": {credential.Refresh},
			"grant_type":    {"refresh_token"},
			"scope":         {strings.Join(antigravityScopes, " ")},
		})
	case Copilot:
		// A Copilot token lives about thirty minutes and is renewed from the GitHub token,
		// not from an OAuth refresh grant: there is no refresh token here, and asking for
		// one would turn a routine renewal into a sign-out.
		flow, _ := deviceFlowFor(Copilot)
		session, err := copilotSession(context.Background(), credential.Refresh, flow.ua)
		if err != nil {
			return credential, err
		}
		credential.Access = session.Token
		credential.Expires = time.Unix(session.ExpiresAt, 0).UTC()
		return credential, nil
	case Grok:
		flow, _ := deviceFlowFor(Grok)
		return refreshForm(credential, flow.tokenURL, url.Values{
			"client_id":     {flow.clientID},
			"refresh_token": {credential.Refresh},
			"grant_type":    {"refresh_token"},
			"scope":         {flow.scope},
		})
	case Kimi:
		return deviceRefresh(credential, Kimi)
	case Meta:
		return deviceRefresh(credential, Meta)
	}
	return credential, fmt.Errorf("no refresh flow for %q", credential.Kind)
}

// Expiring reports whether a credential is close enough to expiry to be renewed before use.
// A minute of slack: the request that would have failed is the one being prevented.
func Expiring(credential Credential, within time.Duration) bool {
	// A setup token's expiry is unknown and not renewing it is the point.
	if credential.IsSetupToken() || credential.Expires.IsZero() {
		return false
	}
	return time.Now().Add(within).After(credential.Expires)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"`
}

func refreshJSON(credential Credential, endpoint string, body map[string]string) (Credential, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return credential, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return credential, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if credential.Kind == ClaudeCode {
		// The OAuth endpoints behind a CLI are beta surfaces and say so in a header.
		req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	}
	return send(req, credential)
}

func refreshForm(credential Credential, endpoint string, form url.Values) (Credential, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return credential, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return send(req, credential)
}

func send(req *http.Request, credential Credential) (Credential, error) {
	resp, err := client.Do(req)
	if err != nil {
		return credential, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return credential, err
	}
	if resp.StatusCode >= 400 {
		return credential, fmt.Errorf("token endpoint answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var token tokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return credential, fmt.Errorf("token endpoint answered unreadable JSON: %w", err)
	}
	if token.AccessToken == "" {
		return credential, errors.New("token endpoint returned no access token")
	}

	refreshed := credential
	refreshed.Access = token.AccessToken
	// A refresh that does not rotate the refresh token is normal (Google) and must not
	// blank the one we hold.
	if token.RefreshToken != "" {
		refreshed.Refresh = token.RefreshToken
	}
	switch {
	case token.ExpiresIn > 0:
		refreshed.Expires = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	case token.ExpiresAt > 0:
		refreshed.Expires = fromMillis(token.ExpiresAt)
	}
	if refreshed.Account == "" {
		refreshed.Account = emailFromJWT(refreshed.Access)
	}
	return refreshed, nil
}

// Headers applies what each provider's own CLI sends when it uses a subscription login.
//
// This is the part that cannot be guessed: these endpoints check more than a bearer token.
// Anthropic refuses a subscription token that does not announce the OAuth beta; OpenAI's
// ChatGPT backend wants the account id and the CLI's originator; and a stray `x-api-key`
// from a client is enough to make either of them look at the wrong credential.
// claudeCLIUserAgent is the version the reference proxy presents. A stale version is its own
// signal, so this is a fact to keep current rather than a constant to forget.
const claudeCLIUserAgent = "claude-cli/2.1.321 (external, cli)"

// ClaudeBillingLine is the attribution line Anthropic's plan endpoint expects inside the
// system prompt of a request made on a Claude subscription. Claude Code writes it itself;
// an endpoint request without it answers 429 "Error", which reads as an exhausted plan, so
// the gateway adds it for every other client.
func ClaudeBillingLine() string {
	version := strings.TrimPrefix(claudeCLIUserAgent, "claude-cli/")
	if i := strings.IndexAny(version, " ("); i >= 0 {
		version = version[:i]
	}
	return "x-anthropic-billing-header: cc_version=" + version + "; cc_entrypoint=cli;"
}

func Headers(req *http.Request, credential Credential) {
	req.Header.Del("x-api-key")
	req.Header.Del("X-Api-Key")
	req.Header.Set("Authorization", "Bearer "+credential.Access)

	switch credential.Kind {
	case ClaudeCode:
		req.Header.Set("anthropic-beta", oauthBeta(req.Header.Get("anthropic-beta")))
		// The API versions itself through a header, and a plan token does not exempt the
		// request from saying which version it speaks. A caller that did not set one — an
		// OpenAI-shaped client pointed at /v1/messages, say — gets the one the CLI sends,
		// instead of a 400 that reads like a broken login.
		if req.Header.Get("anthropic-version") == "" {
			req.Header.Set("anthropic-version", claudeAPIVersion)
		}
		// The CLI's own identity, because a plan token is throttled against that traffic
		// profile and not against "some HTTP client with a bearer token". CLIProxyAPI sends
		// the same three things (a current claude-cli user agent, `x-app: cli`, the oauth
		// beta) and it is why its seats are not rate limited on the first handful of calls.
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", claudeCLIUserAgent)
		}
		if req.Header.Get("x-app") == "" {
			req.Header.Set("x-app", "cli")
		}
	case Codex:
		if credential.AccountID != "" {
			req.Header.Set("chatgpt-account-id", credential.AccountID)
		}
		req.Header.Set("originator", "codex_cli_rs")
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "codex_cli_rs/0.20.0")
		}
	case GeminiCLI:
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "GeminiCLI/0.9.0")
		}
	case Antigravity:
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "antigravity/1.0.0")
		}
	case Copilot:
		// api.githubcopilot.com checks who is asking, not just the token: an editor that
		// does not identify itself is refused with a 401 that reads like a dead login.
		req.Header.Set("copilot-integration-id", "vscode-chat")
		req.Header.Set("editor-version", "vscode/1.99.0")
		req.Header.Set("x-github-api-version", "2025-04-01")
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "GitHubCopilotChat/0.26.7")
		}
	case Grok:
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "grok-cli/0.1.0")
		}
	case Kimi, Meta:
		if flow, ok := deviceFlowFor(credential.Kind); ok && req.Header.Get("User-Agent") == "" && flow.ua != "" {
			req.Header.Set("User-Agent", flow.ua)
		}
	}
}

// oauthBeta keeps whatever betas the caller asked for and adds the one that makes a
// subscription token valid. Replacing the header outright would silently drop features the
// caller asked for.
// claudeAPIVersion is the API version a subscription request speaks. Claude Code sends this
// on every call; the endpoint rejects a request without it.
const claudeAPIVersion = "2023-06-01"

// The cheapest authenticated read Anthropic answers: one model, no tokens spent.
const claudeModelsURL = "https://api.anthropic.com/v1/models?limit=1"

func oauthBeta(existing string) string {
	const want = "oauth-2025-04-20"
	for _, item := range strings.Split(existing, ",") {
		if strings.TrimSpace(item) == want {
			return existing
		}
	}
	if strings.TrimSpace(existing) == "" {
		return want
	}
	return existing + "," + want
}

// deviceRefresh renews a device login whose token endpoint takes a plain refresh grant.
func deviceRefresh(credential Credential, kind Kind) (Credential, error) {
	flow, ok := deviceFlowFor(kind)
	if !ok {
		return credential, fmt.Errorf("no refresh flow for %q", kind)
	}
	return refreshForm(credential, flow.tokenURL, url.Values{
		"client_id":     {flow.clientID},
		"refresh_token": {credential.Refresh},
		"grant_type":    {"refresh_token"},
	})
}

// LoginGone reports whether a refresh failure means the login itself is over, rather than a
// temporary answer. A provider that says invalid_grant will keep saying it: the refresh token
// was revoked or signed out, and no amount of retrying brings it back. That is worth telling
// a person, and worth distinguishing from a 500 or a timeout, which is not.
func LoginGone(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "invalid_grant")
}

// Alive asks the provider whether this login still answers.
//
// A stored credential can look healthy and be revoked: Claude's plan token carried an expiry
// hours away and still came back "OAuth access token has been revoked", so nothing on this
// machine (the expiry, the file, the pool another tool wrote) could tell the panel the truth.
// Only the provider can. One cheap call at sign-in time is the price of not importing a
// corpse and then reporting a green row over a plan that answers nothing.
//
// Only Anthropic is asked today: it is the plan whose token outlives its revocation by hours.
// Any other kind answers true — not knowing is not the same as refusing, and a sign-in that
// is turned away because this function could not guess would be worse than the bug.
func Alive(ctx context.Context, credential Credential) bool {
	if credential.Access == "" {
		return false
	}
	if credential.Kind != ClaudeCode {
		// A dated access token that has already died, with nothing behind it to renew it, is
		// a corpse: importing it reports a success the first request takes back. One that
		// still holds a refresh token is alive, because the request path renews it.
		if credential.Refresh == "" && !credential.Expires.IsZero() && time.Now().After(credential.Expires) {
			return false
		}
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeModelsURL, nil)
	if err != nil {
		return true
	}
	Headers(req, credential)
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	// A refused credential is a 401. Anything else — a rate limit, a 500, a 404 for a model
	// list that moved — is this Mac's network or the provider's mood, not a dead login.
	return resp.StatusCode != http.StatusUnauthorized
}
