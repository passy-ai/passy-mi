package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// loginStore is a settings file of its own: a test that wrote the developer's real panel
// settings would be testing their laptop.
func loginStore(t *testing.T) *settings.Store {
	t.Helper()
	// The shared credential pool is a directory of real accounts. A test that signs in
	// writes there, and one that signs in importing first reads there: without this, the
	// browser tests wrote fixture logins into the developer's own pool, and a later test
	// imported one of them and found a sign-in where it expected none.
	// A test that brings its own pool keeps it.
	if os.Getenv("PASSYBAR_CLI_PROXY_DIR") == "" {
		t.Setenv("PASSYBAR_CLI_PROXY_DIR", filepath.Join(t.TempDir(), "pool"))
	}
	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// loginKeys stands in for the Keychain. The import path writes the credential through it,
// and a headless test must never touch the real login keychain.
type loginKeys struct{ items map[string]string }

func (k *loginKeys) Get(account string) (string, error) {
	if value, ok := k.items[account]; ok {
		return value, nil
	}
	return "", errors.New("no item")
}

func (k *loginKeys) Set(account, secret string) error {
	if k.items == nil {
		k.items = map[string]string{}
	}
	k.items[account] = secret
	return nil
}

func (k *loginKeys) Delete(account string) error {
	delete(k.items, account)
	return nil
}

// A machine with a login already: the route must import, not open a browser. Opening one
// would ask for a password the Mac does not need, and the person would cancel it.
func TestBeginLoginImportsAnExistingLogin(t *testing.T) {
	saved := readCLICredential
	t.Cleanup(func() { readCLICredential = saved })
	readCLICredential = func(kind oauth.Kind) (oauth.Credential, error) {
		if kind != oauth.ClaudeCode {
			t.Fatalf("kind = %q", kind)
		}
		return oauth.Credential{Access: "sk-ant-live", Account: "me@example.dog", Expires: time.Now().Add(time.Hour)}, nil
	}

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	body := strings.NewReader(`{"provider":"anthropic"}`)
	recorder := httptest.NewRecorder()
	srv.beginLogin(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/login", body))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), `"auth":"oauth"`) {
		t.Fatalf("body = %s", recorder.Body)
	}
}

// Criterion: a plan whose login needs a terminal must say so, rather than start a spinner
// that no browser can finish. Gemini's sign-in is an interactive picker.
func TestBeginLoginRefusesAPlanWithNoUnattendedSignIn(t *testing.T) {
	saved := readCLICredential
	t.Cleanup(func() { readCLICredential = saved })
	readCLICredential = func(oauth.Kind) (oauth.Credential, error) { return oauth.Credential{}, oauth.ErrNotFound }

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	recorder := httptest.NewRecorder()
	srv.beginLogin(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/login", strings.NewReader(`{"provider":"gemini"}`)))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), "terminal") {
		t.Fatalf("body = %s", recorder.Body)
	}
}

// Criterion: a plan with no login on this Mac, and a provider whose sign-in is a browser
// tab, must hand back the page to open rather than spawn anything. This is the behaviour
// that replaced the Terminal window.
func TestBeginLoginStartsTheBrowserWhenNothingIsSignedIn(t *testing.T) {
	savedProbe, savedStart := loginProbe, startBrowserFlow
	t.Cleanup(func() {
		loginProbe = savedProbe
		startBrowserFlow = savedStart
		pruneBrowserSessions()
	})
	loginProbe = func(oauth.Kind) (oauth.Credential, error) { return oauth.Credential{}, oauth.ErrNotFound }
	startBrowserFlow = func(kind oauth.Kind) (browserFlow, error) {
		return &fakeBrowser{url: "https://claude.ai/oauth/authorize?state=abc"}, nil
	}

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	recorder := httptest.NewRecorder()
	srv.beginLogin(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/login", strings.NewReader(`{"provider":"anthropic"}`)))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	body := recorder.Body.String()
	for _, want := range []string{`"status":"browser"`, `"session":`, `"authorize_url":"https://claude.ai/oauth/authorize?state=abc"`, `"paste":true`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body = %s, missing %s", body, want)
		}
	}
}

// Criterion: an account CLIProxyAPI, Magpie or Quotio already signed in is imported, not
// signed in again. The pool is the compatibility surface; failing to read it would make
// every one of those apps' users do the flow twice.
func TestBeginLoginImportsFromTheSharedPool(t *testing.T) {
	pool := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", pool)
	file := filepath.Join(pool, "claude-me@example.dog.json")
	payload := `{"type":"claude","access_token":"sk-ant-pooled","refresh_token":"r1","email":"me@example.dog","expired":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(file, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}

	savedProbe := loginProbe
	savedAlive := alive
	t.Cleanup(func() { loginProbe = savedProbe; alive = savedAlive })
	loginProbe = func(oauth.Kind) (oauth.Credential, error) { return oauth.Credential{}, oauth.ErrNotFound }
	alive = func(context.Context, oauth.Credential) bool { return true }

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	recorder := httptest.NewRecorder()
	srv.beginLogin(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/login", strings.NewReader(`{"provider":"anthropic"}`)))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), `"account":"me@example.dog"`) {
		t.Fatalf("body = %s", recorder.Body)
	}
}

// Criterion: a login the provider has revoked is not imported. The pool file said the token
// was good until 2099 and the provider answered 401, which is what made "Sign in" look like
// a success and leave the plan failing.
func TestBeginLoginDoesNotImportARevokedPoolLogin(t *testing.T) {
	pool := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", pool)
	file := filepath.Join(pool, "claude-me@example.dog.json")
	payload := `{"type":"claude","access_token":"sk-ant-revoked","refresh_token":"r1","email":"me@example.dog","expired":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(file, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}

	savedProbe := loginProbe
	savedAlive := alive
	t.Cleanup(func() { loginProbe = savedProbe; alive = savedAlive })
	loginProbe = func(oauth.Kind) (oauth.Credential, error) { return oauth.Credential{}, oauth.ErrNotFound }
	alive = func(context.Context, oauth.Credential) bool { return false }

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	recorder := httptest.NewRecorder()
	srv.beginLogin(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/login", strings.NewReader(`{"provider":"anthropic"}`)))

	if !strings.Contains(recorder.Body.String(), `"status":"browser"`) {
		t.Fatalf("a revoked login was imported instead of signed in: %s", recorder.Body)
	}
}
