// Package oauth turns the subscription logins that already exist on this machine into
// credentials the gateway can use.
//
// The CLI tools — Claude Code, Codex, Gemini CLI — do not authenticate with an API key.
// They sign in with OAuth and keep the result in a file under the user's home directory,
// refreshing it in the background. Those files are the whole difference between "I have a
// Claude Max plan" and "I have an API key": one is a login that already exists, the other
// is a string you paste.
//
// So this package reads those files, imports what it finds into the Keychain, and refreshes
// the token when it ages out. It never asks the user to paste anything, and it never opens
// a browser: the login belongs to the CLI, and the CLI is where a person signs in.
package oauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Kind is which CLI's login this is. The name of the file is the contract; the provider
// slug it can be routed to is a separate thing, because one provider can be reached by
// more than one login flavour.
type Kind string

const (
	ClaudeCode Kind = "claude-code"
	Codex      Kind = "codex"
	GeminiCLI  Kind = "gemini-cli"
	// Devin is a PKCE sign-in with no loopback: its page shows a code, and the client trades
	// that code and its verifier for a session token. Same shape as Claude's manual page.
	Devin Kind = "devin"
)

// Credential is what gets stored in the Keychain: the tokens, plus what a person needs to
// see to know whose plan is being spent.
type Credential struct {
	Kind      Kind      `json:"kind"`
	Access    string    `json:"access_token"`
	Refresh   string    `json:"refresh_token,omitempty"`
	Expires   time.Time `json:"expires_at"`
	Account   string    `json:"account,omitempty"`
	AccountID string    `json:"account_id,omitempty"`
	Plan      string    `json:"plan,omitempty"`
	// Mode separates a pasted setup token from a real login. A setup token is a bearer
	// with no refresh behind it, so the refresh path has to skip it rather than fail a
	// request that was working.
	Mode string `json:"mode,omitempty"`
}

// Found describes a login on disk without importing it: what the panel shows before you
// decide to use it.
type Found struct {
	Kind    Kind      `json:"kind"`
	Path    string    `json:"path"`
	Account string    `json:"account,omitempty"`
	Plan    string    `json:"plan,omitempty"`
	Expires time.Time `json:"expires_at,omitempty"`
	Valid   bool      `json:"valid"`
}

// home resolves the user's home directory once, so a test can stand in a temporary tree.
var home = func() string {
	if dir, err := os.UserHomeDir(); err == nil {
		return dir
	}
	return os.Getenv("HOME")
}

// path is where each CLI keeps its tokens. Read from the CLIs' own locations on purpose:
// a copy we make is a copy that goes stale, and the tool that owns the login should stay
// the owner of it.
func path(kind Kind) string {
	switch kind {
	case ClaudeCode:
		return filepath.Join(home(), ".claude", ".credentials.json")
	case Codex:
		return filepath.Join(home(), ".codex", "auth.json")
	case GeminiCLI:
		return filepath.Join(home(), ".gemini", "oauth_creds.json")
	}
	return ""
}

// Kinds lists what this package knows how to read.
func Kinds() []Kind { return []Kind{ClaudeCode, Codex, GeminiCLI} }

// Detect reports every login present on this machine. A missing file is not an error: it
// means "not signed in with that CLI", which is the normal state of a machine.
func Detect() []Found {
	found := make([]Found, 0, len(Kinds()))
	for _, kind := range Kinds() {
		if credential, loc, err := readLocated(kind); err == nil {
			found = append(found, Found{
				Kind:    kind,
				Path:    loc,
				Account: credential.Account,
				Plan:    credential.Plan,
				Expires: credential.Expires,
				// A login with no usable token is not routable, however fresh its date is:
				// the panel offers "Connect" for a valid one, and a cleared Keychain item
				// would otherwise claim a plan that no request can spend. The account and
				// plan are still reported, because the machine does hold that identity and
				// hiding it is what made the row say nothing at all.
				Valid: credential.Access != "" &&
					(credential.Expires.IsZero() || time.Now().Before(credential.Expires)),
			})
		}
	}
	return found
}

// ErrNotFound is "that CLI has never been signed in on this machine".
var ErrNotFound = errors.New("no login for this CLI on this machine")

// Read parses one CLI's credential.
func Read(kind Kind) (Credential, error) {
	credential, _, err := readLocated(kind)
	return credential, err
}

// readLocated is Read, plus where the credential was found. The location matters on macOS:
// Claude Code keeps its login in the login Keychain, so "the file does not exist" is not the
// same answer as "not signed in", and a panel that says the wrong one sends the user to sign
// in again for no reason.
func readLocated(kind Kind) (Credential, string, error) {
	var (
		data []byte
		loc  string
		err  error
	)
	if kind == ClaudeCode {
		data, loc, err = claudeCredentials()
	} else {
		file := path(kind)
		if file == "" {
			return Credential{}, "", fmt.Errorf("unknown CLI %q", kind)
		}
		loc = file
		data, err = os.ReadFile(file)
	}
	if err != nil {
		if os.IsNotExist(err) {
			return Credential{}, loc, ErrNotFound
		}
		return Credential{}, loc, err
	}

	switch kind {
	case ClaudeCode:
		credential, cerr := readClaude(data)
		return credential, loc, cerr
	case Codex:
		credential, cerr := readCodex(data)
		return credential, loc, cerr
	case GeminiCLI:
		credential, cerr := readGemini(data)
		return credential, loc, cerr
	}
	return Credential{}, loc, fmt.Errorf("unknown CLI %q", kind)
}

// claude's file is nested: the OAuth block lives under `claudeAiOauth`, and the expiry is
// in milliseconds.
//
// `refreshTokenExpiresAt` is read as well because the two expiries fail differently: a Mac
// whose access token has been cleared still holds a usable refresh token and a plan, and
// treating that item as "no login" hid a signed-in machine behind a Log in button.
type claudeFile struct {
	ClaudeAIOauth *struct {
		AccessToken           string   `json:"accessToken"`
		RefreshToken          string   `json:"refreshToken"`
		ExpiresAt             int64    `json:"expiresAt"`
		RefreshTokenExpiresAt int64    `json:"refreshTokenExpiresAt"`
		Scopes                []string `json:"scopes"`
		SubscriptionType      string   `json:"subscriptionType"`
	} `json:"claudeAiOauth"`
}

func readClaude(data []byte) (Credential, error) {
	var doc claudeFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return Credential{}, fmt.Errorf("claude credentials: %w", err)
	}
	if doc.ClaudeAIOauth == nil {
		return Credential{}, errors.New("claude credentials: no claudeAiOauth block")
	}
	block := doc.ClaudeAIOauth
	// The two tokens fail separately, and "the access token is empty" is not the same answer
	// as "nobody is signed in". Claude Code clears the short-lived token between requests and
	// clears both only when the login is gone, so a refresh token is still a login. A file
	// with a plan and an account but no tokens is a signed-out CLI, which is why the caller
	// reports it with no expiry rather than inventing one.
	if block.AccessToken == "" && block.RefreshToken == "" && block.SubscriptionType == "" {
		return Credential{}, errors.New("claude credentials: no token to use")
	}
	expires := fromMillis(block.ExpiresAt)
	if block.AccessToken == "" && block.RefreshTokenExpiresAt > 0 {
		// Nothing to use yet, but the refresh token dates how long the login lasts.
		expires = fromMillis(block.RefreshTokenExpiresAt)
	}
	account := emailFromJWT(block.AccessToken)
	if account == "" {
		// The address is not in a token on macOS: it is in the CLI's own account file, which
		// is written at sign-in and outlives every short-lived token.
		account = claudeAccountFromConfig()
	}
	return Credential{
		Kind:    ClaudeCode,
		Access:  block.AccessToken,
		Refresh: block.RefreshToken,
		Expires: expires,
		Account: account,
		Plan:    block.SubscriptionType,
	}, nil
}

// codex keeps a nested `tokens` object, plus the ChatGPT account id that has to ride on
// every request.
type codexFile struct {
	OpenAIAPIKey *string `json:"OPENAI_API_KEY"`
	Tokens       *struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		AccountID    string `json:"account_id"`
	} `json:"tokens"`
}

func readCodex(data []byte) (Credential, error) {
	var doc codexFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return Credential{}, fmt.Errorf("codex auth: %w", err)
	}
	if doc.Tokens == nil || doc.Tokens.AccessToken == "" {
		return Credential{}, errors.New("codex auth: no tokens block")
	}
	account := emailFromJWT(doc.Tokens.IDToken)
	if account == "" {
		account = emailFromJWT(doc.Tokens.AccessToken)
	}
	return Credential{
		Kind:      Codex,
		Access:    doc.Tokens.AccessToken,
		Refresh:   doc.Tokens.RefreshToken,
		AccountID: doc.Tokens.AccountID,
		Account:   account,
		// Codex's file has no expiry field: only the access token itself says when it stops
		// working. Without this the import looked fresh forever, so nothing ever refreshed it
		// and every read answered 401 against a token that had died hours earlier, while the
		// row showed a tick and the press that was meant to fix it changed nothing.
		Expires: expiryFromJWT(doc.Tokens.AccessToken),
		// The plan is in the ID token's own claims, under OpenAI's namespaced auth block.
		// Without it a Codex row showed an address and no tier, so "is this Pro or Plus"
		// could not be answered from the panel.
		Plan: chatGPTPlanFromJWT(doc.Tokens.IDToken),
	}, nil
}

// chatGPTPlanFromJWT reads the ChatGPT plan tier out of an OpenAI ID token.
//
// The claim lives under the namespaced `https://api.openai.com/auth` object rather than at
// the top level, as either `chatgpt_plan_type` or `plan_type`. Both spellings are seen in
// the wild, so both are read; an absent claim is an empty plan, not an error.
func chatGPTPlanFromJWT(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Auth *struct {
			ChatGPTPlanType string `json:"chatgpt_plan_type"`
			PlanType        string `json:"plan_type"`
		} `json:"https://api.openai.com/auth"`
		ChatGPTPlanType string `json:"chatgpt_plan_type"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	var namespaced, plan string
	if claims.Auth != nil {
		namespaced, plan = claims.Auth.ChatGPTPlanType, claims.Auth.PlanType
	}
	for _, candidate := range []string{namespaced, plan, claims.ChatGPTPlanType} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

// gemini-cli writes Google OAuth the plain way, with the expiry in milliseconds.
type geminiFile struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiryDate   int64  `json:"expiry_date"`
	IDToken      string `json:"id_token"`
}

func readGemini(data []byte) (Credential, error) {
	var doc geminiFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return Credential{}, fmt.Errorf("gemini credentials: %w", err)
	}
	if doc.AccessToken == "" {
		return Credential{}, errors.New("gemini credentials: no access_token")
	}
	account := emailFromJWT(doc.IDToken)
	if account == "" {
		account = emailFromJWT(doc.AccessToken)
	}
	return Credential{
		Kind:    GeminiCLI,
		Access:  doc.AccessToken,
		Refresh: doc.RefreshToken,
		Expires: fromMillis(doc.ExpiryDate),
		Account: account,
	}, nil
}

func fromMillis(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(value)
}

// expiryFromJWT dates a token from its own claims, without verifying it.
//
// The same trust as emailFromJWT and for the same reason: the CLI wrote this file, and the
// question is only when the token stops working. A token that carries no `exp` — or is not a
// token at all, like the fixtures tests write — answers "no date", which reads as "no expiry
// known" everywhere else.
func expiryFromJWT(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

// emailFromJWT reads the payload of an ID/access token without verifying it.
//
// Verification is deliberately absent: this token was handed to us by the CLI that already
// holds it, and the only thing wanted from it is a human name to show in a list. A forged
// name in a local panel is not a threat model worth a signature check on every render.
func emailFromJWT(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email         string `json:"email"`
		PreferredName string `json:"preferred_username"`
		Nickname      string `json:"nickname"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	for _, candidate := range []string{claims.Email, claims.PreferredName, claims.Nickname} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}
