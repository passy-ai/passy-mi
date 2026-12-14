package provider

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Credentials are what a login produces and a request spends. They are stored as one JSON
// bundle in the vault, because the parts are only meaningful together: an access token without
// its refresh token is a credential that expires and cannot be renewed.
type Credentials struct {
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time         `json:"expires_at,omitempty"`
	TokenType    string            `json:"token_type,omitempty"`
	Scopes       []string          `json:"scopes,omitempty"`
	Account      string            `json:"account,omitempty"`
	Extra        map[string]string `json:"extra,omitempty"`
}

// Expiring reports whether the access token is close enough to expiry to renew before use.
// A credential with no expiry is used as it is: some plans do not say, and refreshing on every
// request would burn a token per call.
func (c Credentials) Expiring(within time.Duration) bool {
	if c.ExpiresAt.IsZero() {
		return false
	}
	return time.Now().Add(within).After(c.ExpiresAt)
}

// ErrPending is returned by a device-flow poll while the user has not finished authorising.
// It is not a failure: the caller waits and asks again.
var ErrPending = errors.New("provider: authorisation still pending")

// ErrSlowDown is returned by a device-flow poll when the server asks for a longer interval.
var ErrSlowDown = errors.New("provider: slow down")

// LoginSession is the state of an in-progress login, held by the caller between the two IPC
// calls that start and finish it.
type LoginSession struct {
	State           string        `json:"state"`
	Verifier        string        `json:"verifier,omitempty"`
	Challenge       string        `json:"challenge,omitempty"`
	RedirectURI     string        `json:"redirect_uri,omitempty"`
	URL             string        `json:"url"`
	DeviceCode      string        `json:"device_code,omitempty"`
	UserCode        string        `json:"user_code,omitempty"`
	VerificationURL string        `json:"verification_url,omitempty"`
	Interval        time.Duration `json:"interval,omitempty"`
}

// StartPKCE begins an authorisation-code login: it builds the URL the tray app opens in the
// system browser, and keeps the verifier that makes the returned code useless to anyone else.
//
// The app never sees the verifier; the daemon keeps it and hands back only the URL, so a
// malicious page that intercepts the redirect still cannot exchange the code.
func StartPKCE(cfg OAuth, redirectURI string) (LoginSession, error) {
	if cfg.AuthorizeURL == "" || cfg.ClientID == "" {
		return LoginSession{}, fmt.Errorf("%w: the login has no authorize URL or client id", ErrInvalid)
	}
	if redirectURI == "" {
		redirectURI = cfg.RedirectURI
	}
	if redirectURI == "" {
		return LoginSession{}, fmt.Errorf("%w: the login has no redirect URI", ErrInvalid)
	}
	verifier, err := randomURLSafe(32)
	if err != nil {
		return LoginSession{}, err
	}
	state, err := randomURLSafe(16)
	if err != nil {
		return LoginSession{}, err
	}
	challenge := s256(verifier)

	target, err := url.Parse(cfg.AuthorizeURL)
	if err != nil {
		return LoginSession{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	query := target.Query()
	query.Set("response_type", "code")
	query.Set("client_id", cfg.ClientID)
	query.Set("redirect_uri", redirectURI)
	query.Set("code_challenge", challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("state", state)
	if len(cfg.Scopes) > 0 {
		query.Set("scope", strings.Join(cfg.Scopes, " "))
	}
	for name, value := range cfg.AuthParams {
		query.Set(name, value)
	}
	target.RawQuery = query.Encode()

	return LoginSession{
		State:       state,
		Verifier:    verifier,
		Challenge:   challenge,
		RedirectURI: redirectURI,
		URL:         target.String(),
	}, nil
}

// Exchange trades the code (and the verifier) for credentials.
func Exchange(ctx context.Context, client *http.Client, cfg OAuth, session LoginSession, code string) (Credentials, error) {
	if session.Verifier == "" {
		return Credentials{}, errors.New("provider: the login session has no verifier; start again")
	}
	params := map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  session.RedirectURI,
		"client_id":     cfg.ClientID,
		"code_verifier": session.Verifier,
	}
	if cfg.ClientSecret != "" {
		params["client_secret"] = cfg.ClientSecret
	}
	return tokenRequest(ctx, client, cfg, params)
}

// StartDevice begins a device-code login: the tray app shows the code and opens the
// verification URL, and the daemon polls until the browser side finishes.
func StartDevice(ctx context.Context, client *http.Client, cfg OAuth) (LoginSession, error) {
	if cfg.DeviceCodeURL == "" {
		return LoginSession{}, fmt.Errorf("%w: this login has no device-code endpoint", ErrInvalid)
	}
	form := url.Values{"client_id": {cfg.ClientID}}
	if len(cfg.Scopes) > 0 {
		form.Set("scope", strings.Join(cfg.Scopes, " "))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.DeviceCodeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return LoginSession{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")

	res, err := clientOrDefault(client).Do(request)
	if err != nil {
		return LoginSession{}, fmt.Errorf("provider: device code: %w", err)
	}
	defer res.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return LoginSession{}, fmt.Errorf("provider: device code answered %d: %s", res.StatusCode, truncate(payload, 300))
	}

	var doc struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		Interval        int    `json:"interval"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return LoginSession{}, fmt.Errorf("provider: device code is not JSON: %w", err)
	}
	interval := time.Duration(doc.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return LoginSession{
		DeviceCode:      doc.DeviceCode,
		UserCode:        doc.UserCode,
		VerificationURL: doc.VerificationURI,
		URL:             doc.VerificationURI,
		Interval:        interval,
	}, nil
}

// PollDevice asks once whether the device login has been authorised. The caller loops with
// the session's interval; ErrPending and ErrSlowDown are the two "keep going" answers.
func PollDevice(ctx context.Context, client *http.Client, cfg OAuth, session LoginSession) (Credentials, error) {
	params := map[string]string{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": session.DeviceCode,
		"client_id":   cfg.ClientID,
	}
	credentials, err := tokenRequest(ctx, client, cfg, params)
	var oauthErr *tokenError
	if errors.As(err, &oauthErr) {
		switch oauthErr.Code {
		case "authorization_pending":
			return Credentials{}, ErrPending
		case "slow_down":
			return Credentials{}, ErrSlowDown
		}
	}
	return credentials, err
}

// tokenError is an OAuth error response, kept as a type so the device flow can tell
// "pending" apart from "refused" without string matching.
type tokenError struct {
	Code        string
	Description string
	Status      int
}

func (e *tokenError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("provider: token endpoint answered %d: %s (%s)", e.Status, e.Description, e.Code)
	}
	return fmt.Sprintf("provider: token endpoint answered %d: %s", e.Status, e.Code)
}

func tokenRequest(ctx context.Context, client *http.Client, cfg OAuth, params map[string]string) (Credentials, error) {
	for name, value := range cfg.TokenParams {
		if _, ok := params[name]; !ok {
			params[name] = value
		}
	}

	var (
		body        string
		contentType string
	)
	if cfg.JSON {
		doc, err := json.Marshal(params)
		if err != nil {
			return Credentials{}, err
		}
		body, contentType = string(doc), "application/json"
	} else {
		form := url.Values{}
		for name, value := range params {
			form.Set(name, value)
		}
		body, contentType = form.Encode(), "application/x-www-form-urlencoded"
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(body))
	if err != nil {
		return Credentials{}, err
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("Accept", "application/json")

	res, err := clientOrDefault(client).Do(request)
	if err != nil {
		return Credentials{}, fmt.Errorf("provider: token request: %w", err)
	}
	defer res.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	var doc struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int64  `json:"expires_in"`
		ExpiresAt        int64  `json:"expires_at"` // Codex answers milliseconds
		TokenType        string `json:"token_type"`
		Scope            string `json:"scope"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return Credentials{}, fmt.Errorf("provider: token reply answered %d and is not JSON", res.StatusCode)
	}
	if res.StatusCode != http.StatusOK || doc.Error != "" {
		return Credentials{}, &tokenError{Code: firstNonEmpty(doc.Error, "token_error"), Description: doc.ErrorDescription, Status: res.StatusCode}
	}
	if doc.AccessToken == "" {
		return Credentials{}, fmt.Errorf("provider: token reply carried no access token (%d)", res.StatusCode)
	}

	credentials := Credentials{
		AccessToken:  doc.AccessToken,
		RefreshToken: doc.RefreshToken,
		TokenType:    firstNonEmpty(doc.TokenType, "Bearer"),
	}
	if doc.ExpiresAt > 0 {
		credentials.ExpiresAt = time.UnixMilli(doc.ExpiresAt)
	} else if doc.ExpiresIn > 0 {
		credentials.ExpiresAt = time.Now().Add(time.Duration(doc.ExpiresIn) * time.Second)
	}
	if doc.Scope != "" {
		credentials.Scopes = strings.Fields(doc.Scope)
	}
	return credentials, nil
}

func clientOrDefault(client *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("provider: randomness: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func truncate(payload []byte, n int) string {
	if len(payload) <= n {
		return strings.TrimSpace(string(payload))
	}
	return strings.TrimSpace(string(payload[:n]))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
