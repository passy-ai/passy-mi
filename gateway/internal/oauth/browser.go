package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Browser sign-in, done here rather than by a CLI.
//
// Every provider in this file speaks the same conversation: open a page, catch the redirect
// on loopback, trade the code for tokens. What differs is a handful of strings and one
// encoding, so the flow is written once and each provider is a `browserSpec`. Before this,
// Claude and Codex were handed to their CLIs, which meant a Terminal window, a script on
// disk, and a hidden dependency on a binary at a fixed path.
//
// The client ids, ports and scopes are not ours. They belong to the provider's own client,
// and they are copied verbatim from CLIProxyAPI (`internal/auth/claude`, `codex`,
// `antigravity`), which is what the apps in this space are compatible with. Changing one is
// changing the identity of the app to the provider.

// browserSpec is one provider's end of the conversation.
type browserSpec struct {
	authURL   string
	tokenURL  string
	clientID  string
	secret    string // only Google's desktop client needs one
	scopes    []string
	port      int
	path      string
	extra     map[string]string // extra authorize parameters, verbatim
	form      bool              // Codex posts a form body; Claude posts JSON
	userAgent string
	// apply names the account, plan and account id a sign-in produced. It runs after the
	// tokens are parsed, so a provider whose token says nothing can leave them empty and
	// let the gateway ask its own profile endpoint once.
	apply func(*Credential, *tokenResponse)
	// userinfo is where a provider without an id token says who signed in.
	userinfo string
	// pasteOnly is a provider whose page shows a code instead of redirecting to loopback. It
	// listens on nothing, asks for no redirect_uri, and is finished by SubmitCode.
	pasteOnly bool
}

// Devin's sign-in: a page that shows a code, and the exchange that trades it for a session
// token. The URL carries `cli_pkce_marker=1` because that is what makes the CLI-shaped page
// offer a copyable code instead of trying to redirect nowhere.
const (
	devinAuthURL     = "https://app.devin.ai/auth/cli/continue"
	devinTokenURL    = "https://api.devin.ai/auth/cli/token"
	devinTokenPrefix = "devin-session-token$"
)

// ClaudePro is the Claude Pro / Max subscription. One kind, two names in this package
// because the credential readers have always called it ClaudeCode.
const claudePort = 54545
const claudePath = "/callback"

// claudeAuthURL is the consent page. The client id and token host live in refresh.go,
// because the refresh path needs the same two facts and one copy is always right.
var claudeAuthURL = "https://claude.ai/oauth/authorize"

// The refresh scope is the narrower set; a fresh sign-in also asks for Console.
const (
	claudeScope          = "user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	claudeAuthorizeScope = "org:create_api_key " + claudeScope
)

// Codex is the ChatGPT Plus / Pro / Team subscription.
const codexPort = 1455
const codexPath = "/auth/callback"

var codexAuthURL = "https://auth.openai.com/oauth/authorize"

const codexScope = "openid email profile offline_access"

// browserSpecFor answers which providers are signed in by a tab.
//
// A function rather than a map for the reason the device table is one: the endpoints are
// variables so a test can point them at a local server, and a map initialised at start-up
// would freeze the originals.
func browserSpecFor(kind Kind) (browserSpec, bool) {
	switch kind {
	case ClaudeCode:
		return browserSpec{
			authURL:  claudeAuthURL,
			tokenURL: claudeTokenURL,
			clientID: claudeClientID,
			scopes:   []string{claudeAuthorizeScope},
			port:     claudePort,
			path:     claudePath,
			// `code=true` is Claude Code's own flag: without it the page wants a Console
			// account instead of offering the subscription.
			extra:     map[string]string{"code": "true"},
			userAgent: "axios/1.15.2",
			apply: func(c *Credential, tokens *tokenResponse) {
				// The access token names no address; the gateway's AccountFor fills it in
				// once, on the click, where a short wait is expected.
				c.Expires = expiryFrom(float64(tokens.ExpiresIn))
			},
		}, true

	case Codex:
		return browserSpec{
			authURL:   codexAuthURL,
			tokenURL:  codexTokenURL,
			clientID:  codexClientID,
			scopes:    []string{codexScope},
			port:      codexPort,
			path:      codexPath,
			extra:     map[string]string{"prompt": "login", "id_token_add_organizations": "true", "codex_cli_simplified_flow": "true"},
			form:      true,
			userAgent: "codex-cli/1.0",
			apply: func(c *Credential, tokens *tokenResponse) {
				claims := jwtClaims(tokens.IDToken)
				c.Account = claimString(claims, "email")
				c.AccountID = claimNested(claims, "https://api.openai.com/auth", "chatgpt_account_id")
				if plan := claimNested(claims, "https://api.openai.com/auth", "chatgpt_plan_type"); plan != "" {
					c.Plan = plan
				}
				c.Expires = expiryFrom(float64(tokens.ExpiresIn))
			},
		}, true

	case Devin:
		return browserSpec{
			authURL:   devinAuthURL,
			tokenURL:  devinTokenURL,
			pasteOnly: true,
			apply: func(c *Credential, _ *tokenResponse) {
				// A Devin session token does not expire on a clock the reply names, so no
				// expiry is invented: the refresh path is skipped for a token with no expiry
				// by treating it as a pasted credential.
				c.Mode = "session"
				if !strings.HasPrefix(c.Access, devinTokenPrefix) {
					c.Access = devinTokenPrefix + c.Access
				}
			},
		}, true

	case Antigravity:
		return browserSpec{
			authURL:  googleAuthURL,
			tokenURL: googleTokenURL,
			clientID: antigravityClientID,
			secret:   antigravityClientSecret,
			scopes:   antigravityScopes,
			port:     antigravityPort,
			path:     antigravityPath,
			// `access_type=offline` and `prompt=consent` are what make Google return a
			// refresh token; without them the first sign-in cannot be renewed.
			extra: map[string]string{
				"access_type":            "offline",
				"prompt":                 "consent",
				"include_granted_scopes": "true",
			},
			form:     true,
			userinfo: googleUserURL,
			apply: func(c *Credential, tokens *tokenResponse) {
				c.Account = emailFromJWT(tokens.IDToken)
				c.Expires = expiryFrom(float64(tokens.ExpiresIn))
			},
		}, true
	}
	return browserSpec{}, false
}

// ErrBrowserUnsupported is returned for a provider that has no browser flow.
var ErrBrowserUnsupported = errors.New("this provider has no browser sign-in")

// ErrBrowserBusy is what the panel shows when something else already holds the callback
// port: the sign-in cannot start, and the sentence says why instead of hanging.
var ErrBrowserBusy = errors.New("the sign-in port is in use; quit whatever is holding it and try again")

// ErrBrowserNeedsCode is "this flow has to finish with a code typed in", the fallback for a
// browser that cannot reach loopback.
var ErrBrowserNeedsCode = errors.New("that sign-in needs the code from the browser page")

// BrowserFlow is one sign-in in progress: the consent URL to open, the loopback server that
// waits for the redirect, and the single result it produces.
//
// It is a struct rather than a blocking call so the gateway can start it, hand the URL to the
// panel, and let the panel poll — the same shape the device flows use, because a panel that
// blocks for six minutes cannot draw a cancel button.
type BrowserFlow struct {
	// linger overrides callbackLinger in a test, where thirty seconds is the whole suite.
	linger time.Duration

	Kind    Kind
	State   string `json:"state"`
	URL     string `json:"url"`
	Port    int    `json:"port"`
	Started time.Time

	spec     browserSpec
	verifier string
	listener []net.Listener
	server   *http.Server

	mu     sync.Mutex
	done   bool
	cred   Credential
	failed error
	closed bool
}

// StartBrowser begins a browser sign-in for a provider that has one.
func StartBrowser(kind Kind) (*BrowserFlow, error) {
	spec, ok := browserSpecFor(kind)
	if !ok {
		return nil, ErrBrowserUnsupported
	}
	state, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	verifier, err := randomToken(48)
	if err != nil {
		return nil, err
	}
	flow := &BrowserFlow{
		Kind:     kind,
		State:    state,
		verifier: verifier,
		Started:  time.Now(),
		Port:     spec.port,
		spec:     spec,
	}
	if spec.port > 0 {
		if err := flow.listen(); err != nil {
			return nil, err
		}
	}
	flow.URL = flow.consentURL()
	return flow, nil
}

// BrowserFlowFor reports whether a provider is signed in by a tab rather than a code typed
// into another page.
func BrowserFlowFor(kind Kind) bool {
	_, ok := browserSpecFor(kind)
	return ok
}

// BrowserNeedsCode says whether this provider's flow can also be finished by pasting the
// code from its page. Claude's page shows one; an OpenAI loopback callback never does.
func BrowserNeedsCode(kind Kind) bool {
	if kind == ClaudeCode {
		return true
	}
	spec, ok := browserSpecFor(kind)
	return ok && spec.pasteOnly
}

// ConsentURL is the page to open. It is a method so the gateway can hold this flow behind a
// small interface and run a test without a browser.
func (f *BrowserFlow) ConsentURL() string { return f.URL }

// listen binds the callback. Both loopback families are bound because the browser resolves
// `localhost` to whichever it prefers, and a callback that lands on the other one must not
// look like a sign-in nobody answered.
func (f *BrowserFlow) listen() error {
	address := fmt.Sprintf(":%d", f.Port)
	var listeners []net.Listener
	for _, network := range []string{"tcp4", "tcp6"} {
		host := "127.0.0.1"
		if network == "tcp6" {
			host = "[::1]"
		}
		listener, err := net.Listen(network, host+address)
		if err != nil {
			for _, bound := range listeners {
				_ = bound.Close()
			}
			return ErrBrowserBusy
		}
		listeners = append(listeners, listener)
	}
	f.listener = listeners

	handler := http.NewServeMux()
	handler.HandleFunc(f.spec.path, f.handleCallback)
	// The browser asks for /favicon.ico on the loopback origin; answering 204 keeps the log
	// from filling with 404s that look like failed callbacks.
	handler.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	f.server = &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	for _, listener := range listeners {
		go func(l net.Listener) { _ = f.server.Serve(l) }(listener)
	}
	return nil
}

// consentURL is the page a person has to see, built from the spec with the extra parameters
// the provider requires on top of plain PKCE.
func (f *BrowserFlow) consentURL() string {
	// A page that shows a code takes no client_id, no scope and, above all, no redirect_uri:
	// sending one makes it try to redirect to an address nothing is listening on.
	if f.spec.pasteOnly {
		query := url.Values{}
		query.Set("state", f.State)
		query.Set("code_challenge", pkceChallenge(f.verifier))
		query.Set("code_challenge_method", "S256")
		query.Set("prompt", "select_account")
		// The marker is the vendor's own: it is what makes the CLI flow show a copyable code.
		query.Set("cli_pkce_marker", "1")
		for key, value := range f.spec.extra {
			query.Set(key, value)
		}
		return f.spec.authURL + "?" + query.Encode()
	}
	query := url.Values{}
	query.Set("client_id", f.spec.clientID)
	query.Set("response_type", "code")
	query.Set("redirect_uri", f.redirectURI())
	query.Set("scope", strings.Join(f.spec.scopes, " "))
	query.Set("state", f.State)
	query.Set("code_challenge", pkceChallenge(f.verifier))
	query.Set("code_challenge_method", "S256")
	for key, value := range f.spec.extra {
		query.Set(key, value)
	}
	base := f.spec.authURL
	if kindQuery := f.queryOnly(); len(kindQuery) > 0 {
		base += "?" + kindQuery.Encode()
	}
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	return base + separator + query.Encode()
}

// queryOnly is for a provider whose authorize endpoint already carries fixed query
// parameters in the constant. None of ours do today, but joining with the wrong separator is
// a silent 400 from the provider, so the case is handled once here.
func (f *BrowserFlow) queryOnly() url.Values { return url.Values{} }

func (f *BrowserFlow) redirectURI() string {
	port := f.Port
	if port == 0 {
		// The port is on the spec as well, because the redirect URI is a constant the
		// provider registered: a flow assembled without StartBrowser still has to name the
		// address the token endpoint will check the code against.
		port = f.spec.port
	}
	return fmt.Sprintf("http://localhost:%d%s", port, f.spec.path)
}

// exchangePasted trades a code and its verifier for a token, for the providers whose page does
// not redirect. Two fields, one JSON object, and a reply whose only useful member is the token.
func (f *BrowserFlow) exchangePasted(ctx context.Context, code string) (Credential, error) {
	payload, err := json.Marshal(map[string]string{
		"code":          code,
		"code_verifier": f.verifier,
	})
	if err != nil {
		return Credential{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.spec.tokenURL, strings.NewReader(string(payload)))
	if err != nil {
		return Credential{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if f.spec.userAgent != "" {
		req.Header.Set("User-Agent", f.spec.userAgent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Credential{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Credential{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Credential{}, tokenError(resp.StatusCode, body)
	}
	var decoded struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return Credential{}, fmt.Errorf("could not read the sign-in reply: %w", err)
	}
	if decoded.Token == "" {
		return Credential{}, errors.New("the sign-in reply carried no token")
	}
	credential := Credential{Kind: f.Kind, Access: decoded.Token}
	if f.spec.apply != nil {
		// A provider whose token names no plan is left empty rather than guessed at.
		f.spec.apply(&credential, &tokenResponse{})
	}
	return credential, nil
}

// handleCallback turns a redirect into a credential, once.
func (f *BrowserFlow) handleCallback(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	already := f.done || f.closed
	f.mu.Unlock()
	if already {
		// A double redirect (the browser retrying, the person refreshing the tab) must not
		// exchange a second code or replace a credential that is already stored.
		writeCallbackPage(w, http.StatusOK, "This sign-in is already finished.", true)
		return
	}

	query := r.URL.Query()
	state := query.Get("state")
	if state == "" {
		// Claude puts the state in the code fragment on its manual page; the loopback
		// redirect carries it in the code itself. Accept either so both paths finish.
		_, state = splitCodeState(query.Get("code"))
	}
	if state != f.State {
		// Not the flow we started. Answering with the page rather than the code is the
		// point: a mismatched state is exactly the case PKCE exists to survive.
		writeCallbackPage(w, http.StatusBadRequest, "This sign-in did not start here.", false)
		return
	}
	if problem := query.Get("error"); problem != "" {
		f.finish(Credential{}, fmt.Errorf("sign-in refused: %s", humanError(problem, query.Get("error_description"))))
		writeCallbackPage(w, http.StatusOK, "The sign-in was not completed.", false)
		return
	}
	code, _ := splitCodeState(strings.TrimSpace(query.Get("code")))
	if code == "" {
		f.finish(Credential{}, errors.New("no code came back from the provider"))
		writeCallbackPage(w, http.StatusBadRequest, "The provider sent no code.", false)
		return
	}

	credential, err := f.exchange(r.Context(), code)
	if err != nil {
		f.finish(Credential{}, err)
		writeCallbackPage(w, http.StatusBadGateway, "The provider refused the exchange.", false)
		return
	}
	f.finish(credential, nil)
	writeCallbackPage(w, http.StatusOK, "Signed in. You can close this tab.", true)
}

// exchange trades the code for tokens, in the encoding this provider uses.
func (f *BrowserFlow) exchange(ctx context.Context, code string) (Credential, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	if f.spec.pasteOnly {
		return f.exchangePasted(ctx, code)
	}

	var req *http.Request
	var err error
	if f.spec.form {
		form := url.Values{}
		form.Set("grant_type", "authorization_code")
		form.Set("code", code)
		form.Set("client_id", f.spec.clientID)
		form.Set("redirect_uri", f.redirectURI())
		form.Set("code_verifier", f.verifier)
		if f.spec.secret != "" {
			form.Set("client_secret", f.spec.secret)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, f.spec.tokenURL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		// Claude Code posts JSON, in this field order. A form body is refused.
		payload := struct {
			GrantType    string `json:"grant_type"`
			Code         string `json:"code"`
			RedirectURI  string `json:"redirect_uri"`
			ClientID     string `json:"client_id"`
			CodeVerifier string `json:"code_verifier"`
			State        string `json:"state"`
		}{"authorization_code", code, f.redirectURI(), f.spec.clientID, f.verifier, f.State}
		body, merr := json.Marshal(payload)
		if merr != nil {
			return Credential{}, merr
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, f.spec.tokenURL, strings.NewReader(string(body)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/plain, */*")
		}
	}
	if err != nil {
		return Credential{}, err
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if f.spec.userAgent != "" {
		req.Header.Set("User-Agent", f.spec.userAgent)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Credential{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return Credential{}, tokenError(resp.StatusCode, body)
	}

	var tokens tokenResponse
	if err := json.Unmarshal(body, &tokens); err != nil {
		return Credential{}, errors.New("the provider's answer was not readable")
	}
	if tokens.AccessToken == "" {
		return Credential{}, errors.New("the provider returned no access token")
	}

	credential := Credential{
		Kind:    f.Kind,
		Access:  tokens.AccessToken,
		Refresh: tokens.RefreshToken,
	}
	if f.spec.apply != nil {
		f.spec.apply(&credential, &tokens)
	}
	if credential.Expires.IsZero() {
		credential.Expires = expiryFrom(3600)
	}
	if credential.Account == "" && f.spec.userinfo != "" {
		// A provider without an id token says who signed in here. One request, on the
		// sign-in path only.
		credential.Account = f.userinfoAccount(ctx, tokens.AccessToken)
	}
	return credential, nil
}

func (f *BrowserFlow) userinfoAccount(ctx context.Context, access string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.spec.userinfo, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return ""
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return ""
	}
	return payload.Email
}

// SubmitCode finishes a flow with a code the person copied out of the browser. It is the
// fallback for a browser that cannot reach loopback, and the only way to finish Claude's
// manual page on a locked-down network.
func (f *BrowserFlow) SubmitCode(ctx context.Context, payload string) (Credential, error) {
	code, state := splitCodeState(strings.TrimSpace(payload))
	if code == "" {
		return Credential{}, errors.New("no code in that")
	}
	if state != "" && state != f.State {
		return Credential{}, errors.New("that code belongs to a different sign-in")
	}
	credential, err := f.exchange(ctx, code)
	if err != nil {
		return Credential{}, err
	}
	f.finish(credential, nil)
	return credential, nil
}

// splitCodeState splits `<code>#<state>`, the form Claude's console page shows.
func splitCodeState(payload string) (string, string) {
	if payload == "" {
		return "", ""
	}
	if index := strings.Index(payload, "#"); index >= 0 {
		return strings.TrimSpace(payload[:index]), strings.TrimSpace(payload[index+1:])
	}
	return strings.TrimSpace(payload), ""
}

// tokenError turns a refusal into a sentence. The provider's own words are used when it has
// them: "invalid_grant" means nothing to a person, "the code expired" does.
func tokenError(status int, body []byte) error {
	var payload struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Message          string `json:"message"`
	}
	_ = json.Unmarshal(body, &payload)
	switch {
	case payload.ErrorDescription != "":
		return errors.New(payload.ErrorDescription)
	case payload.Message != "":
		return errors.New(payload.Message)
	case payload.Error != "":
		return errors.New(humanError(payload.Error, ""))
	}
	return fmt.Errorf("the provider refused the exchange (%d)", status)
}

// finish records the one result, and leaves the listener answering for a moment.
//
// Closing it the instant the exchange returns is what made a successful sign-in look like a
// failed one: the browser had already followed the redirect once, and anything that followed
// it again — a reload, a back button, a page that retried — met "connection refused" on a
// port that had just been closed on purpose. The tab is the only thing the person sees, so
// it keeps saying what happened for as long as they are likely to be looking.
func (f *BrowserFlow) finish(credential Credential, err error) {
	f.mu.Lock()
	if f.done || f.closed {
		f.mu.Unlock()
		return
	}
	f.done = true
	f.cred = credential
	f.failed = err
	f.mu.Unlock()

	linger := f.linger
	if linger == 0 {
		linger = callbackLinger
	}
	time.AfterFunc(linger, f.stop)
}

// callbackLinger is how long the page stays reachable after an answer. Long enough for a
// reload and a second look, short enough that a stale port is not left open.
var callbackLinger = 30 * time.Second

// Poll answers whether the person has finished. It never blocks: the panel asks once per
// interval, exactly as it does for a device code.
func (f *BrowserFlow) Poll() (Credential, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed != nil {
		return Credential{}, true, f.failed
	}
	if !f.done {
		return Credential{}, false, nil
	}
	return f.cred, true, nil
}

// SignInState is the value a manual callback has to present. CLIProxyAPI's management API
// answers with it and their clients post it back, so it is read out rather than duplicated.
func (f *BrowserFlow) SignInState() string { return f.State }

// Cancel abandons the flow and frees the port.
func (f *BrowserFlow) Cancel() {
	f.mu.Lock()
	already := f.done || f.closed
	f.closed = true
	f.done = true
	if f.failed == nil {
		f.failed = errors.New("the sign-in was cancelled")
	}
	f.mu.Unlock()
	if !already {
		f.stop()
	}
}

func (f *BrowserFlow) stop() {
	if f.server != nil {
		_ = f.server.Close()
	}
	for _, listener := range f.listener {
		_ = listener.Close()
	}
}

// humanError turns a provider's snake_case refusal into words. It is a refusal from the
// provider, so its description is preferred when there is one.
func humanError(code, description string) string {
	if description != "" {
		return description
	}
	switch code {
	case "access_denied":
		return "access was denied"
	case "invalid_scope":
		return "the app asked for a permission this client is not allowed"
	case "redirect_uri_mismatch":
		return "the redirect address is not registered for this client"
	case "invalid_grant":
		return "the code was not accepted; start the sign-in again"
	}
	return code
}

// writeCallbackPage is the only thing the person sees from this process. It is a browser
// tab, so it gets a few words and a colour, not a debug dump.
func writeCallbackPage(w http.ResponseWriter, status int, message string, ok bool) {
	accent := "#D97757"
	if ok {
		accent = "#4A9E6B"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>Passy</title>
<style>
  body{margin:0;height:100vh;display:grid;place-items:center;background:#111;color:#f2f2f2;
       font:15px/1.5 -apple-system,BlinkMacSystemFont,"Helvetica Neue",sans-serif}
  main{max-width:420px;padding:32px;text-align:center}
  h1{margin:0 0 6px;font-size:19px;font-weight:600}
  p{margin:0;color:#9a9a9a;font-size:13px}
  i{display:block;width:26px;height:3px;border-radius:2px;background:`+accent+`;margin:0 auto 18px}
</style>
<main><i></i><h1>`+html.EscapeString(message)+`</h1>
<p>This window can be closed.</p></main>`)
}

// pkceChallenge is the S256 form of the verifier: base64url without padding, which is what
// the spec and every one of these providers expect.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// randomToken is the entropy behind a state or a verifier. A failure is returned rather than
// panicked: without entropy the flow must not start, but it must not take the process down
// either.
func randomToken(bytes int) (string, error) {
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// claimString reads one top-level string claim.
func claimString(claims map[string]any, key string) string {
	value, _ := claims[key].(string)
	return value
}

// claimNested reads a claim inside a namespaced object, which is where OpenAI puts the
// account id and the plan.
func claimNested(claims map[string]any, namespace, key string) string {
	inner, ok := claims[namespace].(map[string]any)
	if !ok {
		return ""
	}
	value, _ := inner[key].(string)
	return value
}
