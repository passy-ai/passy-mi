package oauth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeIDToken is a JWT whose payload names an account. The signature is not verified by
// anyone here — the point of the test is that the address is read from it.
func fakeIDToken(email string) string {
	payload, _ := json.Marshal(map[string]any{"email": email, "sub": "1234"})
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// freePort asks the kernel for a port and gives it back, so the callback can bind the port
// the flow will advertise in its redirect_uri.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// Criterion: the whole browser round trip works — consent URL, callback, code exchange,
// account, refresh token — without Google being involved.
func TestBrowserFlowCompletesThroughItsCallback(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("bad form: %v", err)
		}
		if r.Form.Get("grant_type") != "authorization_code" {
			t.Errorf("grant_type = %q", r.Form.Get("grant_type"))
		}
		if r.Form.Get("code") != "the-code" {
			t.Errorf("code = %q", r.Form.Get("code"))
		}
		if r.Form.Get("code_verifier") == "" {
			t.Error("no PKCE verifier was sent")
		}
		if r.Form.Get("redirect_uri") == "" {
			t.Error("no redirect_uri was sent")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "ya29.access",
			"refresh_token": "1//refresh",
			"expires_in":    3599,
			"id_token":      fakeIDToken("owner@example.com"),
		})
	}))
	defer tokenServer.Close()

	previousToken, previousPort := googleTokenURL, antigravityPort
	googleTokenURL = tokenServer.URL
	antigravityPort = freePort(t)
	defer func() { googleTokenURL, antigravityPort = previousToken, previousPort }()

	flow, err := StartBrowser(Antigravity)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Cancel()

	// The page a person is sent to has to actually carry the protections, not just an
	// access_token request: PKCE, the state, and the registered loopback address.
	consent, err := url.Parse(flow.ConsentURL())
	if err != nil {
		t.Fatal(err)
	}
	query := consent.Query()
	if query.Get("client_id") != antigravityClientID {
		t.Fatalf("client_id = %q", query.Get("client_id"))
	}
	if query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("pkce = %q / %q", query.Get("code_challenge"), query.Get("code_challenge_method"))
	}
	if query.Get("state") != flow.State {
		t.Fatalf("state = %q, want %q", query.Get("state"), flow.State)
	}
	if got, want := query.Get("redirect_uri"), fmt.Sprintf("http://localhost:%d/oauth-callback", antigravityPort); got != want {
		t.Fatalf("redirect_uri = %q, want %q", got, want)
	}
	if !strings.Contains(query.Get("scope"), "aicode") {
		t.Fatalf("scopes = %q", query.Get("scope"))
	}

	// A state we did not issue is refused, and the flow stays pending: this is the case
	// PKCE exists for.
	wrong := httptest.NewRecorder()
	flow.handleCallback(wrong, httptest.NewRequest(http.MethodGet, "/oauth-callback?state=other&code=x", nil))
	if wrong.Code != http.StatusBadRequest {
		t.Fatalf("wrong-state status = %d", wrong.Code)
	}
	if _, done, _ := flow.Poll(); done {
		t.Fatal("a forged state ended the flow")
	}

	right := httptest.NewRecorder()
	flow.handleCallback(right, httptest.NewRequest(http.MethodGet, "/oauth-callback?state="+flow.State+"&code=the-code", nil))
	if right.Code != http.StatusOK {
		t.Fatalf("callback status = %d", right.Code)
	}
	if !strings.Contains(right.Body.String(), "You can close this tab") {
		t.Fatalf("page = %s", right.Body.String())
	}

	credential, done, err := flow.Poll()
	if !done || err != nil {
		t.Fatalf("poll = done %v, err %v", done, err)
	}
	if credential.Access != "ya29.access" || credential.Refresh != "1//refresh" {
		t.Fatalf("credential = %+v", credential)
	}
	if credential.Account != "owner@example.com" {
		t.Fatalf("account = %q", credential.Account)
	}
	if credential.Kind != Antigravity {
		t.Fatalf("kind = %q", credential.Kind)
	}
	if time.Until(credential.Expires) < 30*time.Minute {
		t.Fatalf("expires = %v", credential.Expires)
	}

	// A second callback must not replace what was already stored.
	again := httptest.NewRecorder()
	flow.handleCallback(again, httptest.NewRequest(http.MethodGet, "/oauth-callback?state="+flow.State+"&code=other", nil))
	if credential, _, _ := flow.Poll(); credential.Access != "ya29.access" {
		t.Fatalf("second callback replaced the credential: %+v", credential)
	}
}

// Criterion: a refusal from the provider is returned as a sentence, and nothing is stored.
func TestBrowserFlowReportsARefusal(t *testing.T) {
	previousPort := antigravityPort
	antigravityPort = freePort(t)
	defer func() { antigravityPort = previousPort }()

	flow, err := StartBrowser(Antigravity)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Cancel()

	recorder := httptest.NewRecorder()
	flow.handleCallback(recorder, httptest.NewRequest(
		http.MethodGet, "/oauth-callback?state="+flow.State+"&error=access_denied&error_description=access+was+denied", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}

	_, done, pollErr := flow.Poll()
	if !done || pollErr == nil {
		t.Fatalf("done = %v, err = %v", done, pollErr)
	}
	if !strings.Contains(pollErr.Error(), "denied") {
		t.Fatalf("error = %v", pollErr)
	}
}

// Criterion: an unsupported provider is refused before any port is bound.
func TestBrowserFlowRefusesAnUnsupportedProvider(t *testing.T) {
	if _, err := StartBrowser(Kimi); err != ErrBrowserUnsupported {
		t.Fatalf("err = %v", err)
	}
}

// Criterion: the flow can be cancelled while pending, and the port is released for the next
// attempt.
func TestBrowserFlowCancelReleasesThePort(t *testing.T) {
	previousPort := antigravityPort
	antigravityPort = freePort(t)
	defer func() { antigravityPort = previousPort }()

	flow, err := StartBrowser(Antigravity)
	if err != nil {
		t.Fatal(err)
	}
	flow.Cancel()

	// Cancelling twice is not an error: the panel's close button and a timeout can race.
	flow.Cancel()

	again, err := StartBrowser(Antigravity)
	if err != nil {
		t.Fatalf("the port was not released: %v", err)
	}
	again.Cancel()
}
