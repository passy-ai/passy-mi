package oauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Device logins are the ones no file on this machine can hold.
//
// Claude Code, Codex and the Gemini CLI are borrowed: the tool installed the login, so we
// read it. Copilot, Grok, Kimi and Meta have no such store — the provider shows a short
// code, the person types it into the provider's own page, and the token comes back over
// the wire. That is the only login shape that works from a menubar panel with nothing
// installed, and it is why it is worth its own implementation rather than a shell-out.
//
// The protocol is RFC 8628 with the per-provider constants below. Each provider's own CLI
// authenticates with the client id recorded here; that id is public — it identifies the
// app, and the code the person types is what authorises.
const (
	Copilot Kind = "copilot"
	Grok    Kind = "grok"
	Kimi    Kind = "kimi"
	Meta    Kind = "meta"
)

// The device-flow errors a caller has to tell apart. Pending is not a failure: it is the
// state the panel spends most of its time in while a person types a code into a browser.
var (
	ErrDevicePending  = errors.New("waiting for the code to be entered")
	ErrDeviceSlowDown = errors.New("the provider asked to be polled more slowly")
	ErrDeviceDenied   = errors.New("the sign-in was denied")
	ErrDeviceExpired  = errors.New("the code expired; start again")
	// ErrDeviceUsed is a code GitHub has already exchanged. Approving fills the page with
	// "you're all set", and the only thing a second exchange can answer is that the code is
	// spent, so calling it "expired" would send somebody looking for a clock.
	ErrDeviceUsed        = errors.New("that code was already used; start again")
	ErrDeviceUnsupported = errors.New("this provider has no device sign-in")
)

// Endpoints are variables so a test can point them at a local server: the protocol shape is
// what matters, and checking it must not need the internet.
var (
	copilotDeviceURL  = "https://github.com/login/device/code"
	copilotTokenURL   = "https://github.com/login/oauth/access_token"
	copilotUserURL    = "https://api.github.com/user"
	copilotSessionURL = "https://api.github.com/copilot_internal/v2/token"

	grokDiscoveryURL = "https://auth.x.ai/.well-known/openid-configuration"

	kimiDeviceURL = "https://auth.kimi.com/api/oauth/device_authorization"
	kimiTokenURL  = "https://auth.kimi.com/api/oauth/token"

	metaDeviceURL = "https://auth.meta.com/oidc/device/authorization/"
	metaTokenURL  = "https://auth.meta.com/oidc/device/token/"
	// The device sign-in produces a session token, not a bearer for the model API. One
	// more call trades it for a key, which is what every request then carries.
	metaKeyURL = "https://api.meta.ai/muse-code/key"
)

// DeviceStart is everything a poll needs, and everything the panel needs to draw the one
// line that matters: "go to this page, type this code".
type DeviceStart struct {
	Kind        Kind
	DeviceCode  string
	UserCode    string
	VerifyURL   string // before the code is typed; what the panel opens
	CompleteURL string // the same page with the code already in it, when the provider gives one
	Interval    time.Duration
	Expires     time.Duration
	TokenURL    string
	Discovery   string // userinfo endpoint, learned from discovery when the provider has one
	UA          string
}

// deviceFlow is the static half of one provider's device sign-in.
type deviceFlow struct {
	deviceURL string
	tokenURL  string
	clientID  string
	scope     string
	discover  string
	userinfo  string
	baseURL   string
	ua        string
	extra     map[string]string
	copilot   bool
}

// deviceFlowFor builds one provider's flow from the current endpoint variables.
//
// A function rather than a table because the table was initialised once at start-up, which
// made the endpoints impossible to redirect: a test that pointed the hostnames at a local
// server still sent the request to github.com.
func deviceFlowFor(kind Kind) (deviceFlow, bool) {
	switch kind {
	case Copilot:
		return deviceFlow{
			deviceURL: copilotDeviceURL,
			tokenURL:  copilotTokenURL,
			// VS Code's Copilot extension. GitHub only hands out Copilot-capable tokens to it.
			clientID: "Iv1.b507a08c87ecfe98",
			scope:    "read:user",
			userinfo: copilotUserURL,
			baseURL:  "https://api.githubcopilot.com",
			extra:    map[string]string{"accept": "application/json"},
			copilot:  true,
		}, true
	case Grok:
		return deviceFlow{
			discover: grokDiscoveryURL,
			// xAI's Grok CLI. The scope set is the CLI's own: without the grok-cli and api
			// scopes the token authorises a login that cannot call a model.
			clientID: "b1a00492-073a-47ea-816f-4c329264a828",
			scope:    "openid profile email offline_access grok-cli:access api:access",
			baseURL:  "https://cli-chat-proxy.grok.com/v1",
			ua:       "grok-cli/0.1.0",
		}, true
	case Kimi:
		return deviceFlow{
			deviceURL: kimiDeviceURL,
			tokenURL:  kimiTokenURL,
			clientID:  "17e5f671-d194-4dfb-9706-5516cb48c098",
			baseURL:   "https://api.kimi.com/coding",
		}, true
	case Meta:
		return deviceFlow{
			deviceURL: metaDeviceURL,
			tokenURL:  metaTokenURL,
			clientID:  "1031625952748946",
			baseURL:   "https://api.meta.ai/v1",
			ua:        "muse-build/1.4.14 (non-interactive; darwin-arm64)",
		}, true
	}
	return deviceFlow{}, false
}

// Discoverable reports whether this kind signs in with a device code at all. The panel asks
// before it draws a button, so a row never offers a flow the gateway cannot run.
func Discoverable(kind Kind) bool {
	_, ok := deviceFlowFor(kind)
	return ok
}

// BaseURL is where a request carrying this login's token should go. Empty for a kind that
// is not a device login.
func BaseURL(kind Kind) string {
	if flow, ok := deviceFlowFor(kind); ok {
		return flow.baseURL
	}
	if kind == Antigravity {
		// Cloud Code Assist, which is the surface the Antigravity client itself uses. The
		// `v1internal` prefix is part of the path rather than the host, so it is added by
		// the adapter that speaks this API, not here.
		return "https://cloudcode-pa.googleapis.com"
	}
	return ""
}

// StartDevice asks the provider for a code. It returns the code and the page to type it
// into; nothing is stored until the person finishes, which is why cancelling costs nothing.
func StartDevice(ctx context.Context, kind Kind) (DeviceStart, error) {
	flow, ok := deviceFlowFor(kind)
	if !ok {
		return DeviceStart{}, ErrDeviceUnsupported
	}

	start := DeviceStart{Kind: kind, TokenURL: flow.tokenURL, UA: flow.ua}
	if flow.discover != "" {
		discovered, err := discover(ctx, flow.discover, flow.ua)
		if err != nil {
			return DeviceStart{}, err
		}
		flow.deviceURL = discovered.DeviceAuthorizationEndpoint
		start.TokenURL = discovered.TokenEndpoint
		start.Discovery = discovered.UserinfoEndpoint
	}

	form := url.Values{"client_id": {flow.clientID}}
	if flow.scope != "" {
		form.Set("scope", flow.scope)
	}
	var body struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := devicePost(ctx, flow.deviceURL, form, flow, &body); err != nil {
		return DeviceStart{}, err
	}
	if strings.TrimSpace(body.DeviceCode) == "" || strings.TrimSpace(body.UserCode) == "" {
		return DeviceStart{}, errors.New("the provider did not return a code")
	}

	start.DeviceCode = body.DeviceCode
	start.UserCode = body.UserCode
	start.VerifyURL = body.VerificationURI
	start.CompleteURL = body.VerificationURIComplete
	start.Interval = time.Duration(body.Interval) * time.Second
	if start.Interval < 5*time.Second {
		// GitHub answers 5, Meta and Kimi 5, and polling faster is a 429 with no message
		// worth reading. The floor is the protocol's, not ours.
		start.Interval = 5 * time.Second
	}
	start.Expires = time.Duration(body.ExpiresIn) * time.Second
	if start.Expires <= 0 {
		start.Expires = 15 * time.Minute
	}
	return start, nil
}

// PollDevice asks once whether the code has been entered.
//
// One call, not a loop: the gateway holds the session and the panel polls the gateway, so
// there is exactly one place that can time a code out and exactly one place that stores the
// credential when it arrives.
func PollDevice(ctx context.Context, start DeviceStart) (Credential, error) {
	flow, ok := deviceFlowFor(start.Kind)
	if !ok {
		return Credential{}, ErrDeviceUnsupported
	}

	form := url.Values{
		"client_id":   {flow.clientID},
		"device_code": {start.DeviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	var body struct {
		AccessToken      string  `json:"access_token"`
		RefreshToken     string  `json:"refresh_token"`
		TokenType        string  `json:"token_type"`
		ExpiresIn        float64 `json:"expires_in"`
		IDToken          string  `json:"id_token"`
		Error            string  `json:"error"`
		ErrorDescription string  `json:"error_description"`
	}
	if err := devicePost(ctx, start.TokenURL, form, flow, &body); err != nil {
		return Credential{}, err
	}

	switch body.Error {
	case "":
		// A successful answer, fall through.
	case "authorization_pending":
		return Credential{}, ErrDevicePending
	case "slow_down":
		return Credential{}, ErrDeviceSlowDown
	case "access_denied":
		return Credential{}, ErrDeviceDenied
	case "expired_token":
		return Credential{}, ErrDeviceExpired
	case "bad_verification_code", "incorrect_device_code":
		return Credential{}, ErrDeviceUsed
	default:
		return Credential{}, fmt.Errorf("%s: %s", body.Error, body.ErrorDescription)
	}
	if body.AccessToken == "" {
		return Credential{}, errors.New("the provider did not return a token")
	}

	credential := Credential{
		Kind:    start.Kind,
		Access:  body.AccessToken,
		Refresh: body.RefreshToken,
		Expires: expiryFrom(body.ExpiresIn),
	}

	if start.Kind == Meta {
		// The device token authenticates the person; it does not authorise a completion.
		key, err := metaAPIKey(ctx, body.AccessToken, flow.ua)
		if err != nil {
			return Credential{}, err
		}
		credential.Access = key
		// The session token is kept as the refresh material: it is what mints the next key
		// without a second trip through the consent page.
		credential.Refresh = body.AccessToken
	}

	if flow.copilot {
		// A GitHub token is not a Copilot token. The exchange is the same call the
		// extension makes, and it is what turns "signed in to GitHub" into something the
		// Copilot endpoint will answer.
		session, err := copilotSession(ctx, body.AccessToken, flow.ua)
		if err != nil {
			return Credential{}, err
		}
		credential.Access = session.Token
		credential.Refresh = body.AccessToken
		credential.Expires = time.Unix(session.ExpiresAt, 0).UTC()
	}

	credential.Account = accountForDevice(ctx, start, flow, credential, body.IDToken)
	credential.Plan = planFromToken(credential.Access)
	return credential, nil
}

// deviceClient is slower than the package client on purpose. GitHub's device-code endpoint
// answers in six to eight seconds from this machine on a good day, and the 20s shared client
// turned a slow answer into "context deadline exceeded (Client.Timeout exceeded while
// awaiting headers)" printed inside the row -- an error about Go's timers shown to somebody
// trying to sign in.
var deviceClient = &http.Client{Timeout: 45 * time.Second}

// cancelExchange is the one thing a caller cannot do on the person's behalf: revoking the
// grant is a provider-side action, and letting the code expire is the honest equivalent.

// discover resolves an OIDC discovery document into the three endpoints a device login uses.
func discover(ctx context.Context, discoveryURL, ua string) (discovered, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return discovered{}, err
	}
	req.Header.Set("accept", "application/json")
	setUA(req, ua)
	resp, err := deviceClient.Do(req)
	if err != nil {
		return discovered{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return discovered{}, fmt.Errorf("the sign-in server answered %d", resp.StatusCode)
	}
	var doc discovered
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return discovered{}, err
	}
	if doc.DeviceAuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
		return discovered{}, errors.New("the sign-in server did not describe a device flow")
	}
	return doc, nil
}

type discovered struct {
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
	TokenEndpoint               string `json:"token_endpoint"`
	UserinfoEndpoint            string `json:"userinfo_endpoint"`
}

// devicePost sends one form to one endpoint and decodes the answer.
func devicePost(ctx context.Context, endpoint string, form url.Values, flow deviceFlow, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	req.Header.Set("accept", "application/json")
	setUA(req, flow.ua)
	for name, value := range flow.extra {
		req.Header.Set(name, value)
	}
	if flow.deviceURL == kimiDeviceURL {
		// Kimi's sign-in server refuses a request that does not identify the device.
		for name, value := range kimiHeaders() {
			req.Header.Set(name, value)
		}
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	// GitHub answers 200 with `{"error": "authorization_pending"}`; every other provider
	// answers 400 with the same field. Both are decoded the same way, so a pending code is
	// never mistaken for a transport failure.
	if err := json.Unmarshal(data, out); err != nil {
		if resp.StatusCode >= 400 {
			return fmt.Errorf("the sign-in server answered %d", resp.StatusCode)
		}
		return err
	}
	return nil
}

// copilotRefusal is the sentence inside GitHub's refusal, not the JSON around it.
//
// A body like {"error_details":{"message":"No access to GitHub Copilot found. You are
// currently logged in as x."},"notification_id":"no_copilot_access","title":"Sign up for
// GitHub Copilot"} is one sentence worth reading, printed four times over by a raw dump.
func copilotRefusal(body []byte) string {
	var envelope struct {
		ErrorDetails struct {
			Message string `json:"message"`
		} `json:"error_details"`
		Message string `json:"message"`
		Title   string `json:"title"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		for _, candidate := range []string{
			envelope.ErrorDetails.Message, envelope.Message, envelope.Title,
		} {
			if trimmed := strings.TrimSpace(candidate); trimmed != "" {
				return trimmed
			}
		}
	}
	// An HTML page or a plain sentence: hand back a bounded slice of it rather than nothing.
	detail := strings.Join(strings.Fields(string(body)), " ")
	if len(detail) > 200 {
		detail = detail[:200]
	}
	return detail
}

// copilotSession trades the GitHub token for a short-lived Copilot token.
func copilotSession(ctx context.Context, githubToken, ua string) (copilotToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, copilotSessionURL, nil)
	if err != nil {
		return copilotToken{}, err
	}
	req.Header.Set("authorization", "Bearer "+githubToken)
	req.Header.Set("accept", "application/json")
	// This route is the editor's, not the API's: GitHub answers 403 to a bare request even
	// for an account with Copilot, and identifies the caller by these instead of by scope.
	req.Header.Set("Copilot-Integration-Id", "vscode-chat")
	req.Header.Set("Editor-Version", "vscode/1.104.1")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.30.0")
	setUA(req, ua)
	if ua == "" {
		req.Header.Set("User-Agent", "GitHubCopilotChat/0.30.0")
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return copilotToken{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// GitHub's refusals are specific: no Copilot on the account, a suspended seat, a token
		// from the wrong client. The number alone sent people looking for a bug in this
		// gateway, and the raw body printed JSON at them, so the sentence is what travels.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		detail := copilotRefusal(body)
		if detail == "" {
			return copilotToken{}, fmt.Errorf("GitHub refused the Copilot exchange (%d)", resp.StatusCode)
		}
		return copilotToken{}, fmt.Errorf(
			"GitHub refused the Copilot exchange (%d): %s", resp.StatusCode, detail)
	}
	var token copilotToken
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&token); err != nil {
		return copilotToken{}, err
	}
	if token.Token == "" || token.ExpiresAt == 0 {
		return copilotToken{}, errors.New("GitHub returned no Copilot token")
	}
	return token, nil
}

type copilotToken struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
}

// accountForDevice answers "whose plan is this" for the fourth kind of provider that has no
// local file to read it from. A JWT claim is enough where the token carries one; GitHub
// needs its own call, because the account is a handle rather than an address.
func accountForDevice(ctx context.Context, start DeviceStart, flow deviceFlow, credential Credential, idToken string) string {
	for _, token := range []string{idToken, credential.Access} {
		if email := emailFromJWT(token); email != "" {
			return email
		}
	}
	userinfo := flow.userinfo
	if start.Discovery != "" {
		userinfo = start.Discovery
	}
	if userinfo == "" {
		return ""
	}
	bearer := credential.Access
	if start.Kind == Copilot {
		// The exchange secret is the GitHub token; the account is a GitHub handle.
		bearer = credential.Refresh
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userinfo, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("authorization", "Bearer "+bearer)
	req.Header.Set("accept", "application/json")
	setUA(req, flow.ua)
	resp, err := deviceClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var user struct {
		Email string `json:"email"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&user); err != nil {
		return ""
	}
	if user.Login != "" {
		return user.Login
	}
	if user.Email != "" {
		return user.Email
	}
	return user.Name
}

// planFromToken reads a plan name out of a JWT when the provider puts one there. It is a
// display detail: an empty string is fine, a wrong one would not be.
func planFromToken(token string) string {
	claims := jwtClaims(token)
	for _, key := range []string{"plan", "subscription", "tier"} {
		if value, ok := claims[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

// kimiHeaders identify the device, which Kimi's sign-in requires.
var (
	kimiOnce sync.Once
	kimiID   string
)

func kimiHeaders() map[string]string {
	kimiOnce.Do(func() {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err == nil {
			kimiID = hex.EncodeToString(buf[:])
		}
	})
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "passy-bar"
	}
	return map[string]string{
		"X-Msh-Platform":     "passy-bar",
		"X-Msh-Version":      "1.0.0",
		"X-Msh-Device-Name":  hostname,
		"X-Msh-Device-Model": "mac",
		"X-Msh-Device-Id":    kimiID,
	}
}

func setUA(req *http.Request, ua string) {
	if ua != "" {
		req.Header.Set("user-agent", ua)
	}
}

func expiryFrom(seconds float64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(seconds * float64(time.Second))).UTC()
}

// jwtClaims reads a token's payload without verifying it. The token came from the provider
// over TLS a moment ago; the only thing wanted here is a plan name to show in a row. A
// forged claim in a local panel is not a threat model worth a signature check per render,
// and the same reasoning already keeps emailFromJWT unverified.
func jwtClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil
	}
	return claims
}

// metaAPIKey trades the device session token for the key the model API accepts.
//
// Without this the connection looks signed in and every request answers 401: the token the
// device flow returns identifies the account, and the key is a separate thing minted from
// it.
func metaAPIKey(ctx context.Context, sessionToken, ua string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, metaKeyURL, strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	req.Header.Set("authorization", "Bearer "+sessionToken)
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	setUA(req, ua)

	resp, err := deviceClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("the key exchange returned %d", resp.StatusCode)
	}
	var payload struct {
		APIKey string `json:"api_key"`
		Key    string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.APIKey == "" {
		payload.APIKey = payload.Key
	}
	if payload.APIKey == "" {
		return "", errors.New("the provider returned no key")
	}
	return payload.APIKey, nil
}
