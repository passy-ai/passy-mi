// Package provider is the one place that knows what an upstream is.
//
// Three things reach a model vendor, and they differ in every part that matters — where the
// credential comes from, whether it expires, how it is presented, and what a request costs.
//
//	oauth         a login the CLI already made (Claude Code, Codex): an access token with a
//	              refresh token, refreshed before it expires, never sent anywhere but upstream.
//	subscription  a plan with an API of its own (OpenCode Go, Command Code): a long-lived token
//	              and a request window, spent in requests rather than dollars.
//	api           a pay-per-use platform (OpenAI, Anthropic, OpenRouter, Together, Groq): a key,
//	              a base URL, one of three header shapes, and a token price table.
//
// The type below is deliberately one type with a kind, not three with an interface: the router
// has to treat them uniformly to fall back from one to the next, and the differences that
// genuinely exist (refresh versus no refresh, quota versus dollars) are fields.
package provider

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Kind is the authentication model, which is the distinction that changes behaviour.
type Kind string

const (
	KindOAuth        Kind = "oauth"
	KindSubscription Kind = "subscription"
	KindAPI          Kind = "api"
)

// AuthStyle is how the credential leaves this process. A provider that expects the key in a
// query string or a custom header gets that; nothing is guessed and nothing is sent twice.
type AuthStyle string

const (
	AuthBearer AuthStyle = "bearer"    // Authorization: Bearer <key>
	AuthXAPI   AuthStyle = "x-api-key" // x-api-key: <key>
	AuthCustom AuthStyle = "custom"    // AuthHeader names the header
	AuthNone   AuthStyle = "none"      // the credential is carried in the URL by the provider
)

// Protocol says which schema the upstream speaks, so the proxy knows whether to translate.
type Protocol string

const (
	ProtocolOpenAI    Protocol = "openai"
	ProtocolAnthropic Protocol = "anthropic"
	ProtocolCodex     Protocol = "codex"
	ProtocolGemini    Protocol = "gemini"
)

// OAuth describes a login the tray app can drive: where to send the browser, what to ask for,
// and where to trade the code (or refresh token) for an access token.
type OAuth struct {
	// Login names the CLI family, for display and for picking default endpoints.
	Login string `json:"login"`
	// AuthorizeURL and TokenURL are absolute. They are fields, not constants, because two
	// vendors use the same OAuth shape and a local mock has to be reachable in a test.
	AuthorizeURL string   `json:"authorize_url"`
	TokenURL     string   `json:"token_url"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	// DeviceCodeURL is set for a login that uses the device flow instead of a loopback
	// redirect. Empty means PKCE with a browser redirect.
	DeviceCodeURL string `json:"device_code_url,omitempty"`
	// RedirectURI is the loopback address the browser is sent back to.
	RedirectURI string `json:"redirect_uri,omitempty"`
	// AuthParams are added to the authorize URL (Anthropic wants `code=true`, for instance).
	AuthParams map[string]string `json:"auth_params,omitempty"`
	// TokenParams are added to the token exchange.
	TokenParams map[string]string `json:"token_params,omitempty"`
	// JSON sends the token exchange as JSON instead of a form, which Claude and Codex both
	// do. Getting this wrong is a 400 that does not say why.
	JSON bool `json:"json,omitempty"`
}

// Quota is a subscription plan's allowance, expressed the way the plan bills.
type Quota struct {
	Requests      int64 `json:"requests,omitempty"`
	Tokens        int64 `json:"tokens,omitempty"`
	WindowSeconds int64 `json:"window_seconds,omitempty"`
}

// Price is what a model costs, in dollars per million tokens.
type Price struct {
	InputPerMTok  float64 `json:"input_per_mtok"`
	OutputPerMTok float64 `json:"output_per_mtok"`
	// CacheReadPerMTok is often a tenth of input; zero means "not priced separately".
	CacheReadPerMTok float64 `json:"cache_read_per_mtok,omitempty"`
}

// Cost prices a completed request.
func (p Price) Cost(input, output, cached int64) float64 {
	return (float64(input)/1e6)*p.InputPerMTok +
		(float64(output)/1e6)*p.OutputPerMTok +
		(float64(cached)/1e6)*p.CacheReadPerMTok
}

// Provider is one upstream connection.
type Provider struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     Kind     `json:"kind"`
	Protocol Protocol `json:"protocol"`
	BaseURL  string   `json:"base_url"`

	// Auth is how the credential is presented. A custom style names its header.
	AuthStyle  AuthStyle         `json:"auth_style"`
	AuthHeader string            `json:"auth_header,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`

	// Secret is the vault entry holding the credential: an API key, a subscription token, or
	// the JSON OAuth bundle. The value is never in this struct.
	Secret string `json:"secret"`

	OAuth *OAuth `json:"oauth,omitempty"`
	Quota *Quota `json:"quota,omitempty"`

	// Models is what this connection serves, and Prices is what each one costs. A
	// subscription has neither prices nor a catalogue of dollars.
	Models []string         `json:"models,omitempty"`
	Prices map[string]Price `json:"prices,omitempty"`
	// Account and Plan are display only: whose plan it is and what it is called.
	Account string `json:"account,omitempty"`
	Plan    string `json:"plan,omitempty"`
	// Disabled takes the connection out of routing without deleting it.
	Disabled bool `json:"disabled,omitempty"`
}

var (
	// ErrInvalid is returned for a provider that cannot be dispatched — a missing base URL, an
	// unknown auth style, a custom style without a header.
	ErrInvalid = errors.New("provider: invalid")
)

// Validate refuses a configuration that would fail at request time instead of at save time.
func (p Provider) Validate() error {
	if p.ID == "" {
		return fmt.Errorf("%w: empty id", ErrInvalid)
	}
	if p.Name == "" {
		return fmt.Errorf("%w: %q has no name", ErrInvalid, p.ID)
	}
	parsed, err := url.Parse(p.BaseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%w: %q has base URL %q", ErrInvalid, p.ID, p.BaseURL)
	}
	switch p.Kind {
	case KindOAuth, KindSubscription, KindAPI:
	default:
		return fmt.Errorf("%w: %q has kind %q", ErrInvalid, p.ID, p.Kind)
	}
	switch p.AuthStyle {
	case AuthBearer, AuthXAPI, AuthNone:
	case AuthCustom:
		if strings.TrimSpace(p.AuthHeader) == "" {
			return fmt.Errorf("%w: %q uses a custom header but names none", ErrInvalid, p.ID)
		}
	default:
		return fmt.Errorf("%w: %q has auth style %q", ErrInvalid, p.ID, p.AuthStyle)
	}
	if p.Secret == "" {
		return fmt.Errorf("%w: %q has no secret entry", ErrInvalid, p.ID)
	}
	if p.Kind == KindOAuth && (p.OAuth == nil || p.OAuth.TokenURL == "") {
		return fmt.Errorf("%w: %q is an OAuth connection without a token URL", ErrInvalid, p.ID)
	}
	return nil
}

// Endpoint joins the base URL with a data-plane path without doubling a shared prefix:
// base ".../v1" plus "/v1/chat/completions" must not become "/v1/v1/chat/completions".
func (p Provider) Endpoint(path string) string {
	base := strings.TrimSuffix(p.BaseURL, "/")
	if base == "" {
		return path
	}
	if strings.HasPrefix(path, "/v1/") && strings.HasSuffix(base, "/v1") {
		return base + strings.TrimPrefix(path, "/v1")
	}
	return base + path
}

// Apply injects the credential and this provider's headers into an outbound request.
//
// This is the only place a credential is written onto a request, which is the property that
// makes "the header is stripped on the way in" checkable: nothing else knows how.
func (p Provider) Apply(req *http.Request, credential string) {
	// Both inbound header shapes are removed unconditionally, whatever this provider uses. A
	// virtual key that survived to an upstream would be spent as that upstream's credential,
	// and one that survived beside a real one would leak the caller's key to the vendor.
	req.Header.Del("Authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("X-Api-Key")

	switch p.AuthStyle {
	case AuthBearer:
		req.Header.Set("Authorization", "Bearer "+credential)
	case AuthXAPI:
		req.Header.Set("x-api-key", credential)
	case AuthCustom:
		req.Header.Set(p.AuthHeader, credential)
	case AuthNone:
		// Some endpoints carry the token in the path; the caller built it.
	}
	for name, value := range p.Headers {
		req.Header.Set(name, value)
	}
}

// IsSubscription reports whether this connection is billed in plan windows, not dollars.
func (p Provider) IsSubscription() bool {
	return p.Kind == KindOAuth || p.Kind == KindSubscription
}

// Cost prices a reply for a provider that bills per token. A subscription returns zero: its
// cost is the plan, which is already paid.
func (p Provider) Cost(model string, input, output, cached int64) float64 {
	if p.IsSubscription() {
		return 0
	}
	if price, ok := p.Prices[model]; ok {
		return price.Cost(input, output, cached)
	}
	return 0
}
