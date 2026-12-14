package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// fakeBrowser is a sign-in in progress without a browser: it answers "pending" a few times
// and then hands back the credential the callback would have produced.
type fakeBrowser struct {
	url     string
	cred    oauth.Credential
	pending int
	fail    error
	polls   int
	closed  bool
}

func (f *fakeBrowser) ConsentURL() string { return f.url }

func (f *fakeBrowser) SignInState() string { return "state" }

// SubmitCode is the paste path: the fake treats the payload as the credential it was holding.
func (f *fakeBrowser) SubmitCode(context.Context, string) (oauth.Credential, error) {
	if f.fail != nil {
		return oauth.Credential{}, f.fail
	}
	f.polls = f.pending + 1
	return f.cred, nil
}

func (f *fakeBrowser) Poll() (oauth.Credential, bool, error) {
	f.polls++
	if f.fail != nil {
		return oauth.Credential{}, true, f.fail
	}
	if f.polls <= f.pending {
		return oauth.Credential{}, false, nil
	}
	return f.cred, true, nil
}

func (f *fakeBrowser) Cancel() { f.closed = true }

func browserHarness(t *testing.T, flow *fakeBrowser) *Server {
	t.Helper()
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	previous := startBrowserFlow
	startBrowserFlow = func(kind oauth.Kind) (browserFlow, error) { return flow, nil }
	t.Cleanup(func() { startBrowserFlow = previous })
	return srv
}

func postJSON(t *testing.T, srv *Server, handler func(http.ResponseWriter, *http.Request), path, body string) (int, map[string]any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	// These routes are the operator's, and the key is the operator.
	request.Header.Set(GatewayHeader, srv.cfg.Store.Snapshot().GatewayKey)
	srv.localMutation(recorder, request)
	var out map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &out)
	return recorder.Code, out
}

// Criterion: a browser sign-in becomes an ordinary connection, and polling twice does not
// create it twice — the panel polls once per interval and a dropped response must not turn
// one sign-in into two providers.
func TestBrowserSignInBecomesAConnection(t *testing.T) {
	flow := &fakeBrowser{
		url:     "https://accounts.google.com/o/oauth2/v2/auth?state=abc",
		pending: 1,
		cred: oauth.Credential{
			Kind:    oauth.Antigravity,
			Access:  "ya29.access",
			Refresh: "1//refresh",
			Expires: time.Now().Add(time.Hour),
			Account: "demo@example.com",
		},
	}
	srv := browserHarness(t, flow)

	code, started := postJSON(t, srv, srv.startBrowser, "/v1/providers/oauth/browser", `{"provider":"antigravity"}`)
	if code != http.StatusOK {
		t.Fatalf("start status = %d: %v", code, started)
	}
	data := started["data"].(map[string]any)
	session := data["session"].(string)
	if session == "" {
		t.Fatal("no session id")
	}
	if !strings.HasPrefix(data["authorize_url"].(string), "https://accounts.google.com") {
		t.Fatalf("authorize_url = %v", data["authorize_url"])
	}

	code, pending := postJSON(t, srv, srv.pollBrowser, "/v1/providers/oauth/browser/poll", `{"session":"`+session+`"}`)
	if code != http.StatusOK {
		t.Fatalf("poll status = %d", code)
	}
	if got := pending["data"].(map[string]any)["status"]; got != "pending" {
		t.Fatalf("first poll = %v, want pending", got)
	}

	code, done := postJSON(t, srv, srv.pollBrowser, "/v1/providers/oauth/browser/poll", `{"session":"`+session+`"}`)
	if code != http.StatusOK {
		t.Fatalf("poll status = %d", code)
	}
	payload := done["data"].(map[string]any)
	if payload["status"] != "done" {
		t.Fatalf("status = %v (%v)", payload["status"], payload["message"])
	}
	if payload["account"] != "demo@example.com" {
		t.Fatalf("account = %v", payload["account"])
	}

	var stored []struct {
		Login   string
		Account string
		BaseURL string
		Auth    string
	}
	for _, provider := range srv.cfg.Store.Snapshot().Providers {
		stored = append(stored, struct {
			Login   string
			Account string
			BaseURL string
			Auth    string
		}{provider.Login, provider.Account, provider.BaseURL, provider.Auth})
	}
	if len(stored) != 1 {
		t.Fatalf("providers = %+v", stored)
	}
	if stored[0].Login != string(oauth.Antigravity) || stored[0].Account != "demo@example.com" {
		t.Fatalf("stored = %+v", stored[0])
	}
	if stored[0].BaseURL != "https://cloudcode-pa.googleapis.com" {
		t.Fatalf("base = %q", stored[0].BaseURL)
	}
	if stored[0].Auth != "oauth" {
		t.Fatalf("auth = %q", stored[0].Auth)
	}

	// The third poll answers "done" again without a second connection.
	postJSON(t, srv, srv.pollBrowser, "/v1/providers/oauth/browser/poll", `{"session":"`+session+`"}`)
	if got := len(srv.cfg.Store.Snapshot().Providers); got != 1 {
		t.Fatalf("providers after re-poll = %d", got)
	}
}

// Criterion: a refused consent is reported as a refusal, and nothing is stored.
func TestBrowserRefusalStoresNothing(t *testing.T) {
	flow := &fakeBrowser{url: "https://accounts.google.com/x", fail: errTestRefused}
	srv := browserHarness(t, flow)

	_, started := postJSON(t, srv, srv.startBrowser, "/v1/providers/oauth/browser", `{"provider":"antigravity"}`)
	session := started["data"].(map[string]any)["session"].(string)

	_, done := postJSON(t, srv, srv.pollBrowser, "/v1/providers/oauth/browser/poll", `{"session":"`+session+`"}`)
	payload := done["data"].(map[string]any)
	if payload["status"] != "error" || payload["message"] == "" {
		t.Fatalf("payload = %v", payload)
	}
	if got := len(srv.cfg.Store.Snapshot().Providers); got != 0 {
		t.Fatalf("providers = %d, want none", got)
	}
}

// Criterion: cancelling frees the flow, so the port is not held by an abandoned sign-in.
func TestBrowserCancelFreesTheFlow(t *testing.T) {
	flow := &fakeBrowser{url: "https://accounts.google.com/x"}
	srv := browserHarness(t, flow)

	_, started := postJSON(t, srv, srv.startBrowser, "/v1/providers/oauth/browser", `{"provider":"antigravity"}`)
	session := started["data"].(map[string]any)["session"].(string)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/v1/providers/oauth/browser", strings.NewReader(`{"session":"`+session+`"}`))
	request.Header.Set(GatewayHeader, srv.cfg.Store.Snapshot().GatewayKey)
	srv.localMutation(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("cancel status = %d", recorder.Code)
	}
	if !flow.closed {
		t.Fatal("the flow was not cancelled")
	}
	if getBrowserSession(session) != nil {
		t.Fatal("the session was not dropped")
	}
}

// Criterion: an unknown provider is refused by name rather than starting a browser for
// nothing.
func TestBrowserSignInRefusesAnUnknownProvider(t *testing.T) {
	srv := browserHarness(t, &fakeBrowser{})
	code, body := postJSON(t, srv, srv.startBrowser, "/v1/providers/oauth/browser", `{"provider":"nope"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("status = %d: %v", code, body)
	}
}

var errTestRefused = &testError{"sign-in refused: access was denied"}

type testError struct{ message string }

func (e *testError) Error() string { return e.message }

// TestBrowserAliasesShareOneSignIn: the panel calls the row anthropic, a client following
// CLIProxyAPI calls it claude, and both mean one sign-in in one tab. Two sessions meant the
// second start lost the callback port to the first.
func TestBrowserAliasesShareOneSignIn(t *testing.T) {
	flow := &fakeBrowser{url: "https://claude.ai/oauth/authorize?state=abc", cred: oauth.Credential{Kind: oauth.ClaudeCode, Access: "a"}}
	srv := browserHarness(t, flow)
	t.Cleanup(pruneBrowserSessions)

	first := httptest.NewRecorder()
	srv.startBrowser(first, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/browser", strings.NewReader(`{"provider":"anthropic"}`)))
	second := httptest.NewRecorder()
	srv.startBrowser(second, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/browser", strings.NewReader(`{"provider":"claude"}`)))

	var one, two map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &one)
	_ = json.Unmarshal(second.Body.Bytes(), &two)
	firstData, _ := one["data"].(map[string]any)
	secondData, _ := two["data"].(map[string]any)
	if firstData == nil || secondData == nil {
		t.Fatalf("first = %s, second = %s", first.Body, second.Body)
	}
	if firstData["session"] != secondData["session"] {
		t.Errorf("two sessions for one plan: %v and %v", firstData["session"], secondData["session"])
	}
}
