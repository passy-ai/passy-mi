package oauth

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeHome points the package at a temporary tree, the way a real machine has a real one.
//
// It also stands in a clean login Keychain. The real one belongs to whoever is running the
// tests: without this, a developer signed in to Claude Code fails the clean-machine test for
// being signed in.
func fakeHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	previous := home
	home = func() string { return dir }
	t.Cleanup(func() { home = previous })

	savedKeychain := readClaudeKeychain
	readClaudeKeychain = func() ([]byte, error) { return nil, ErrNotFound }
	t.Cleanup(func() { readClaudeKeychain = savedKeychain })
	return dir
}

func write(t *testing.T, dir, name string, doc any) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// jwt builds an unsigned token with a payload, which is all this package ever reads.
func jwt(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

// A machine with all three CLIs signed in must report all three, with the name a person
// would recognise — not three anonymous blobs.
func TestDetectReadsEveryCLILogin(t *testing.T) {
	dir := fakeHome(t)
	expiry := time.Now().Add(2 * time.Hour).UnixMilli()

	write(t, dir, ".claude/.credentials.json", map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":      jwt(t, map[string]any{"email": "claude@example.com"}),
			"refreshToken":     "refresh-claude",
			"expiresAt":        expiry,
			"subscriptionType": "max",
		},
	})
	write(t, dir, ".codex/auth.json", map[string]any{
		"tokens": map[string]any{
			"access_token":  "codex-access",
			"refresh_token": "refresh-codex",
			"account_id":    "acct-123",
			"id_token":      jwt(t, map[string]any{"email": "codex@example.com"}),
		},
	})
	write(t, dir, ".gemini/oauth_creds.json", map[string]any{
		"access_token":  "gemini-access",
		"refresh_token": "refresh-gemini",
		"expiry_date":   expiry,
		"id_token":      jwt(t, map[string]any{"email": "gemini@example.com"}),
	})

	found := Detect()
	if len(found) != 3 {
		t.Fatalf("want three logins, got %d: %+v", len(found), found)
	}
	byKind := map[Kind]Found{}
	for _, item := range found {
		byKind[item.Kind] = item
	}
	cases := map[Kind]string{
		ClaudeCode: "claude@example.com",
		Codex:      "codex@example.com",
		GeminiCLI:  "gemini@example.com",
	}
	for kind, want := range cases {
		if got := byKind[kind].Account; got != want {
			t.Fatalf("%s account is %q, want %q", kind, got, want)
		}
		if !byKind[kind].Valid {
			t.Fatalf("%s should read as valid two hours before expiry", kind)
		}
	}
	if byKind[ClaudeCode].Plan != "max" {
		t.Fatalf("claude plan is %q, want max", byKind[ClaudeCode].Plan)
	}

	credential, err := Read(Codex)
	if err != nil {
		t.Fatalf("read codex: %v", err)
	}
	if credential.AccountID != "acct-123" {
		t.Fatalf("codex account id is %q — it has to ride on every request", credential.AccountID)
	}
}

// No file means "that CLI was never signed in", which is not a failure and must not look
// like one: a machine with nothing connected starts with an empty list, not a broken panel.
func TestDetectOnACleanMachine(t *testing.T) {
	fakeHome(t)
	if found := Detect(); len(found) != 0 {
		t.Fatalf("want no logins, got %+v", found)
	}
	if _, err := Read(ClaudeCode); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// The refresh request is the part that cannot be guessed, so it is pinned per provider:
// JSON body and the OAuth beta header for Claude, JSON with the client id for Codex,
// form-encoded with a client secret for Google.
func TestRefreshShapesTheRequestEachProviderWants(t *testing.T) {
	var seen struct {
		path        string
		contentType string
		beta        string
		body        map[string]string
		form        map[string]string
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.path = r.URL.Path
		seen.contentType = r.Header.Get("Content-Type")
		seen.beta = r.Header.Get("anthropic-beta")
		if strings.HasPrefix(seen.contentType, "application/x-www-form-urlencoded") {
			_ = r.ParseForm()
			seen.form = map[string]string{}
			for key := range r.Form {
				seen.form[key] = r.Form.Get(key)
			}
		} else {
			_ = json.NewDecoder(r.Body).Decode(&seen.body)
		}
		// Google does not rotate the refresh token; the others do. Both shapes appear
		// here because both have to be handled without losing what we hold.
		payload := map[string]any{"access_token": "fresh-access", "expires_in": 3600}
		if r.URL.Path != "/google" {
			payload["refresh_token"] = "rotated"
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()

	// The endpoints this test shifts are package state, and a cleanup that assigned them to
	// themselves left them pointed at a server this test closes: the next test to refresh
	// without setting them would have dialled a dead port, in test order.
	savedClaude, savedCodex, savedGoogle := claudeTokenURL, codexTokenURL, googleTokenURL
	t.Cleanup(func() { claudeTokenURL, codexTokenURL, googleTokenURL = savedClaude, savedCodex, savedGoogle })

	claudeTokenURL = server.URL + "/claude"
	credential, err := Refresh(Credential{Kind: ClaudeCode, Access: "old", Refresh: "r-claude"})
	if err != nil {
		t.Fatalf("claude refresh: %v", err)
	}
	if seen.path != "/claude" || seen.contentType != "application/json" {
		t.Fatalf("claude refresh sent %s %s", seen.path, seen.contentType)
	}
	if seen.body["grant_type"] != "refresh_token" || seen.body["refresh_token"] != "r-claude" {
		t.Fatalf("claude refresh body: %+v", seen.body)
	}
	if seen.beta != "oauth-2025-04-20" {
		t.Fatalf("claude refresh must announce the OAuth beta, got %q", seen.beta)
	}
	if credential.Access != "fresh-access" || credential.Refresh != "rotated" {
		t.Fatalf("claude credential after refresh: %+v", credential)
	}
	if credential.Expires.Before(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("expiry from expires_in was not applied: %v", credential.Expires)
	}

	codexTokenURL = server.URL + "/codex"
	if _, err := Refresh(Credential{Kind: Codex, Refresh: "r-codex"}); err != nil {
		t.Fatalf("codex refresh: %v", err)
	}
	if seen.body["client_id"] != codexClientID || seen.body["scope"] != "openid profile email" {
		t.Fatalf("codex refresh body: %+v", seen.body)
	}

	googleTokenURL = server.URL + "/google"
	gemini, err := Refresh(Credential{Kind: GeminiCLI, Refresh: "r-gemini"})
	if err != nil {
		t.Fatalf("gemini refresh: %v", err)
	}
	if !strings.HasPrefix(seen.contentType, "application/x-www-form-urlencoded") {
		t.Fatalf("google wants a form, got %s", seen.contentType)
	}
	if seen.form["grant_type"] != "refresh_token" || seen.form["client_secret"] == "" {
		t.Fatalf("gemini refresh form: %+v", seen.form)
	}
	// Google does not rotate the refresh token; a refresh must not blank the one we hold.
	if gemini.Refresh != "r-gemini" {
		t.Fatalf("refresh token was lost: %+v", gemini)
	}
}

// A rejected refresh says what the endpoint said. "Unauthorized" with no body is the error
// that makes someone reinstall an app instead of signing in again.
func TestRefreshFailureKeepsTheReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
	}))
	defer server.Close()

	previous := claudeTokenURL
	claudeTokenURL = server.URL
	t.Cleanup(func() { claudeTokenURL = previous })

	_, err := Refresh(Credential{Kind: ClaudeCode, Refresh: "dead"})
	if err == nil {
		t.Fatal("want an error for a rejected refresh")
	}
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("error should carry the endpoint's reason, got %v", err)
	}
}

// The headers are the difference between a subscription token that works and one that is
// rejected: a leftover x-api-key, a missing beta flag, a missing ChatGPT account id.
func TestHeadersPerProvider(t *testing.T) {
	claude := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	claude.Header.Set("x-api-key", "leftover")
	claude.Header.Set("anthropic-beta", "prompt-caching-2024-07-31")
	Headers(claude, Credential{Kind: ClaudeCode, Access: "tok"})
	if claude.Header.Get("x-api-key") != "" {
		t.Fatal("a leftover x-api-key must be removed: it is a second credential")
	}
	if got := claude.Header.Get("anthropic-beta"); !strings.Contains(got, "oauth-2025-04-20") || !strings.Contains(got, "prompt-caching-2024-07-31") {
		t.Fatalf("betas were replaced instead of extended: %q", got)
	}
	if got := claude.Header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("authorization is %q", got)
	}

	codex := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	Headers(codex, Credential{Kind: Codex, Access: "tok", AccountID: "acct-9"})
	if codex.Header.Get("chatgpt-account-id") != "acct-9" {
		t.Fatal("the ChatGPT account id is required by the Codex backend")
	}
	if codex.Header.Get("originator") != "codex_cli_rs" {
		t.Fatal("Codex requests are attributed by originator")
	}
}

func TestExpiring(t *testing.T) {
	if !Expiring(Credential{Expires: time.Now().Add(30 * time.Second)}, time.Minute) {
		t.Fatal("a token expiring in 30s should be refreshed before use")
	}
	if Expiring(Credential{Expires: time.Now().Add(2 * time.Hour)}, time.Minute) {
		t.Fatal("a token with two hours left should be used as it is")
	}
	if Expiring(Credential{}, time.Minute) {
		t.Fatal("a credential with no expiry should not be refreshed on every request")
	}
}

// The Keychain printer encodes what it cannot print. A credential that comes back as hex is
// still a credential, and reading it as JSON is the kind of failure that looks like a
// corrupted login, so the decode is pinned.
func TestKeychainHexValueIsDecoded(t *testing.T) {
	secret := `{"claudeAiOauth":{"accessToken":"sk-ant-x","subscriptionType":"pro"}}`
	encoded := hex.EncodeToString([]byte(secret))
	if got := string(decodeKeychainValue([]byte(encoded + "\n"))); got != secret {
		t.Fatalf("hex value was not decoded: %q", got)
	}
	if got := string(decodeKeychainValue([]byte(secret))); got != secret {
		t.Fatalf("a plain value must pass through: %q", got)
	}
	if got := decodeKeychainValue([]byte("  \n")); len(got) != 0 {
		t.Fatalf("an empty value must stay empty, got %q", got)
	}
}

// A machine whose Keychain read fails is a machine with no login, not a machine with a
// permanently broken one.
func TestMissingKeychainItemIsNotAnError(t *testing.T) {
	saved := readClaudeKeychain
	readClaudeKeychain = func() ([]byte, error) { return nil, ErrNotFound }
	t.Cleanup(func() { readClaudeKeychain = saved })

	fakeHome(t)
	if _, err := Read(ClaudeCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// Codex's file never says when its tokens stop working; only the token does.
//
// Without that date the credential read as fresh forever, so nothing refreshed it and every
// read answered 401 against a token that had died hours before, while the row showed a tick.
func TestCodexDatesItsTokenFromTheToken(t *testing.T) {
	dir := fakeHome(t)
	past := time.Now().Add(-15 * time.Hour).Unix()
	write(t, dir, ".codex/auth.json", map[string]any{
		"tokens": map[string]any{
			"access_token":  jwt(t, map[string]any{"exp": past, "email": "codex@example.com"}),
			"refresh_token": "refresh-codex",
			"id_token":      jwt(t, map[string]any{"email": "codex@example.com"}),
		},
	})

	credential, err := Read(Codex)
	if err != nil {
		t.Fatalf("read codex: %v", err)
	}
	if credential.Expires.IsZero() {
		t.Fatal("codex credential has no expiry — nothing will ever refresh it")
	}
	if !Expiring(credential, time.Minute) {
		t.Fatalf("a token that died 15 hours ago must read as expiring, expiry is %s", credential.Expires)
	}
	for _, item := range Detect() {
		if item.Kind == Codex && item.Valid {
			t.Fatal("a dead access token must not be reported as a valid login")
		}
	}
}

// A dead token with nothing behind it is not alive, whatever the file says. Importing it
// reports a success the first request takes back — which is what "adding Codex does nothing"
// looked like from the panel.
func TestAliveRefusesATokenNothingCanRenew(t *testing.T) {
	dead := Credential{
		Kind:    Codex,
		Access:  jwt(t, map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}),
		Expires: time.Now().Add(-time.Hour),
	}
	if Alive(context.Background(), dead) {
		t.Fatal("a dead token with no refresh token is not alive")
	}
	dead.Refresh = "refresh-codex"
	if !Alive(context.Background(), dead) {
		t.Fatal("a dead token that can be renewed is alive: the request path refreshes it")
	}
	unknown := Credential{Kind: Codex, Access: "opaque", Refresh: "refresh-codex"}
	if !Alive(context.Background(), unknown) {
		t.Fatal("an undated token is not a dead one; not knowing must not read as refusing")
	}
}
