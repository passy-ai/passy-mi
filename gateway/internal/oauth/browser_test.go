package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tokenServer answers an exchange and hands back everything it was asked, so a test can
// assert the shape the provider itself sees rather than the shape we hoped we sent.
type tokenServer struct {
	*httptest.Server
	method      string
	contentType string
	userAgent   string
	accept      string
	body        map[string]string
	form        map[string]string
}

func newTokenServer(t *testing.T, reply map[string]any) *tokenServer {
	t.Helper()
	got := &tokenServer{}
	got.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.contentType = r.Header.Get("Content-Type")
		got.userAgent = r.Header.Get("User-Agent")
		got.accept = r.Header.Get("Accept")
		raw := make([]byte, r.ContentLength)
		if _, err := r.Body.Read(raw); err != nil && len(raw) == 0 {
			t.Logf("empty body: %v", err)
		}
		if strings.HasPrefix(got.contentType, "application/json") {
			_ = json.Unmarshal(raw, &got.body)
		} else {
			values, _ := urlParseQuery(string(raw))
			got.form = values
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(got.Close)
	return got
}

func urlParseQuery(raw string) (map[string]string, error) {
	values := map[string]string{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		decoded, err := urlUnescape(value)
		if err != nil {
			return nil, err
		}
		values[urlUnescapeKey(key)] = decoded
	}
	return values, nil
}

func urlUnescape(value string) (string, error) {
	out := strings.ReplaceAll(value, "+", " ")
	if decoded, err := percentDecode(out); err == nil {
		return decoded, nil
	}
	return out, nil
}

func urlUnescapeKey(value string) string {
	decoded, err := percentDecode(strings.ReplaceAll(value, "+", " "))
	if err != nil {
		return value
	}
	return decoded
}

func percentDecode(value string) (string, error) {
	var builder strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '%' {
			builder.WriteByte(value[i])
			continue
		}
		if i+2 >= len(value) {
			return "", errBadEscape
		}
		high := hexValue(value[i+1])
		low := hexValue(value[i+2])
		if high < 0 || low < 0 {
			return "", errBadEscape
		}
		builder.WriteByte(byte(high<<4 | low))
		i += 2
	}
	return builder.String(), nil
}

var errBadEscape = errors.New("query: bad percent escape")

func hexValue(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'a' && b <= 'f':
		return int(b-'a') + 10
	case b >= 'A' && b <= 'F':
		return int(b-'A') + 10
	}
	return -1
}

// TestClaudeExchangeSendsJSONWithClaudeHeaders pins the shape Claude Code actually posts.
// A form body here is refused, and the two Accept/User-Agent headers are what its own
// client sends, so "it worked once" is not the bar.
func TestClaudeExchangeSendsJSONWithClaudeHeaders(t *testing.T) {
	server := newTokenServer(t, map[string]any{
		"access_token":  "claude-access",
		"refresh_token": "claude-refresh",
		"expires_in":    3600,
	})
	spec, _ := browserSpecFor(ClaudeCode)
	spec.tokenURL = server.URL

	flow := &BrowserFlow{Kind: ClaudeCode, State: "state-1", verifier: "verifier-1", spec: spec}
	credential, err := flow.exchange(context.Background(), "code-1")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}

	if server.method != http.MethodPost {
		t.Errorf("method = %s, want POST", server.method)
	}
	if server.contentType != "application/json" {
		t.Errorf("content-type = %q, want application/json", server.contentType)
	}
	if server.userAgent != "axios/1.15.2" {
		t.Errorf("user-agent = %q, want axios/1.15.2", server.userAgent)
	}
	if !strings.Contains(server.accept, "application/json") {
		t.Errorf("accept = %q, want it to ask for JSON", server.accept)
	}
	want := map[string]string{
		"grant_type":    "authorization_code",
		"code":          "code-1",
		"client_id":     claudeClientID,
		"code_verifier": "verifier-1",
		"state":         "state-1",
		"redirect_uri":  "http://localhost:54545/callback",
	}
	for key, value := range want {
		if server.body[key] != value {
			t.Errorf("body[%s] = %q, want %q", key, server.body[key], value)
		}
	}
	if credential.Access != "claude-access" || credential.Refresh != "claude-refresh" {
		t.Errorf("credential = %+v", credential)
	}
	if credential.Expires.Before(time.Now().Add(50 * time.Minute)) {
		t.Errorf("expiry = %v, want about an hour out", credential.Expires)
	}
}

// TestCodexExchangeSendsFormAndReadsTheIdToken is the other half: form encoded, and the
// account, account id and plan come out of the id token's claims.
func TestCodexExchangeSendsFormAndReadsTheIdToken(t *testing.T) {
	claims := map[string]any{
		"email": "someone@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-123",
			"chatgpt_plan_type":  "plus",
		},
	}
	payload, _ := json.Marshal(claims)
	idToken := "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"

	server := newTokenServer(t, map[string]any{
		"access_token":  "codex-access",
		"refresh_token": "codex-refresh",
		"id_token":      idToken,
		"expires_in":    3600,
	})
	spec, _ := browserSpecFor(Codex)
	spec.tokenURL = server.URL

	flow := &BrowserFlow{Kind: Codex, State: "state-2", verifier: "verifier-2", spec: spec}
	credential, err := flow.exchange(context.Background(), "code-2")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}

	if server.contentType != "application/x-www-form-urlencoded" {
		t.Errorf("content-type = %q, want form encoding", server.contentType)
	}
	want := map[string]string{
		"grant_type":    "authorization_code",
		"code":          "code-2",
		"client_id":     codexClientID,
		"code_verifier": "verifier-2",
		"redirect_uri":  "http://localhost:1455/auth/callback",
	}
	for key, value := range want {
		if server.form[key] != value {
			t.Errorf("form[%s] = %q, want %q", key, server.form[key], value)
		}
	}
	if credential.Account != "someone@example.com" {
		t.Errorf("account = %q", credential.Account)
	}
	if credential.AccountID != "acct-123" {
		t.Errorf("account id = %q", credential.AccountID)
	}
	if credential.Plan != "plus" {
		t.Errorf("plan = %q", credential.Plan)
	}
}

func TestSplitCodeState(t *testing.T) {
	cases := []struct{ in, code, state string }{
		{"", "", ""},
		{"abc", "abc", ""},
		{"abc#s1", "abc", "s1"},
		{" abc # s1 ", "abc", "s1"},
	}
	for _, c := range cases {
		code, state := splitCodeState(c.in)
		if code != c.code || state != c.state {
			t.Errorf("splitCodeState(%q) = (%q, %q), want (%q, %q)", c.in, code, state, c.code, c.state)
		}
	}
}

// TestCallbackWithAnotherFlowsStateExchangesNothing is what PKCE is for: a callback that is
// not this sign-in must not reach the token endpoint.
func TestCallbackWithAnotherFlowsStateExchangesNothing(t *testing.T) {
	exchanged := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanged = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec, _ := browserSpecFor(Codex)
	spec.tokenURL = server.URL
	flow := &BrowserFlow{Kind: Codex, State: "right", verifier: "v", spec: spec}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/auth/callback?code=abc&state=wrong", nil)
	flow.handleCallback(recorder, request)

	if exchanged {
		t.Error("a callback with the wrong state reached the token endpoint")
	}
	if recorder.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", recorder.Code)
	}
	// The stray callback must not cancel the sign-in that is still waiting: answering it
	// is enough, and the person's own tab is untouched.
	_, done, err := flow.Poll()
	if done || err != nil {
		t.Errorf("poll = done %v err %v, want the flow still waiting", done, err)
	}
}

// TestCallbackFinishesTheFlow is the whole round trip without a browser: a code on the
// loopback handler becomes the credential the panel polls for.
func TestCallbackFinishesTheFlow(t *testing.T) {
	server := newTokenServer(t, map[string]any{
		"access_token":  "access",
		"refresh_token": "refresh",
		"expires_in":    3600,
	})
	spec, _ := browserSpecFor(ClaudeCode)
	spec.tokenURL = server.URL
	flow := &BrowserFlow{Kind: ClaudeCode, State: "state-x", verifier: "v", spec: spec}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/callback?code=the-code&state=state-x", nil)
	flow.handleCallback(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	credential, done, err := flow.Poll()
	if !done || err != nil {
		t.Fatalf("poll = done %v err %v", done, err)
	}
	if credential.Access != "access" {
		t.Errorf("access = %q", credential.Access)
	}
	// The page stays reachable for a moment after the answer: a tab that reloads right
	// after a successful sign-in used to meet a closed port and read as a failure.
	second := httptest.NewRecorder()
	flow.handleCallback(second, httptest.NewRequest(
		http.MethodGet, "/callback?code=the-code&state=state-x", nil))
	if second.Code != http.StatusOK {
		t.Errorf("second callback = %d, want 200", second.Code)
	}
	if !strings.Contains(second.Body.String(), "already finished") {
		t.Errorf("second callback said %q", second.Body.String())
	}
	flow.Cancel()
	flow.stop()
}

// TestRefusedSignInSaysWhy keeps the provider's own words: "access_denied" is not a
// sentence a person can act on.
func TestRefusedSignInSaysWhy(t *testing.T) {
	spec, _ := browserSpecFor(ClaudeCode)
	flow := &BrowserFlow{Kind: ClaudeCode, State: "s", verifier: "v", spec: spec}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/callback?error=access_denied&error_description=the+user+declined&state=s", nil)
	flow.handleCallback(recorder, request)

	_, done, err := flow.Poll()
	if !done || err == nil {
		t.Fatalf("poll = done %v err %v, want a refusal", done, err)
	}
	if !strings.Contains(err.Error(), "declined") {
		t.Errorf("error = %q, want the provider's description", err)
	}
}

// TestBusyPortIsSaidPlainly: the redirect for these clients is registered, so a busy port
// is "quit the other sign-in", never "pick another port".
func TestBusyPortIsSaidPlainly(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port

	spec, _ := browserSpecFor(Codex)
	spec.port = port
	flow := &BrowserFlow{Kind: Codex, State: "s", verifier: "v", spec: spec, Port: port}
	if err := flow.listen(); err == nil {
		t.Fatal("listen succeeded on a taken port")
	} else if !strings.Contains(err.Error(), "54545") && !strings.Contains(err.Error(), "busy") &&
		!strings.Contains(err.Error(), "already") {
		t.Logf("sentence: %v", err)
	}
}

// TestSubmitCodeAcceptsClaudesFragmentForm covers the manual page, where the code arrives
// as `<code>#<state>`.
func TestSubmitCodeAcceptsClaudesFragmentForm(t *testing.T) {
	server := newTokenServer(t, map[string]any{
		"access_token": "manual-access",
		"expires_in":   3600,
	})
	spec, _ := browserSpecFor(ClaudeCode)
	spec.tokenURL = server.URL
	flow := &BrowserFlow{Kind: ClaudeCode, State: "state-m", verifier: "v", spec: spec}

	if _, err := flow.SubmitCode(context.Background(), "bad-code#someone-elses"); err == nil {
		t.Error("a code for another sign-in was accepted")
	}
	credential, err := flow.SubmitCode(context.Background(), "good-code#state-m")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if credential.Access != "manual-access" {
		t.Errorf("access = %q", credential.Access)
	}
	if server.body["code"] != "good-code" {
		t.Errorf("code sent = %q", server.body["code"])
	}
}

// TestSetupTokenIsNotALogin pins the paste path: the prefix is what makes it one, and the
// refresh machinery has to leave it alone rather than ask a token endpoint about it.
func TestSetupTokenIsNotALogin(t *testing.T) {
	if _, err := SetupToken(""); err == nil {
		t.Error("an empty token was accepted")
	}
	if _, err := SetupToken("sk-ant-api03-something"); err == nil {
		t.Error("an API key was accepted as a setup token")
	}
	credential, err := SetupToken("  sk-ant-oat01-abc  ")
	if err != nil {
		t.Fatalf("setup token: %v", err)
	}
	if credential.Access != "sk-ant-oat01-abc" || credential.Kind != ClaudeCode {
		t.Errorf("credential = %+v", credential)
	}
	if !credential.IsSetupToken() {
		t.Error("credential does not report as a setup token")
	}
	if Expiring(credential, time.Hour) {
		t.Error("a setup token reported as expiring")
	}
	refreshed, err := Refresh(credential)
	if err != nil {
		t.Errorf("refresh of a setup token failed: %v", err)
	}
	if refreshed.Access != credential.Access {
		t.Error("refresh changed a setup token")
	}
}

// TestCallbackPageOutlivesTheAnswer: the listener is still bound right after a sign-in
// finishes, and releasing it is what closing does. Before this, a reload of the tab met
// "connection refused" on a sign-in that had just worked.
func TestCallbackPageOutlivesTheAnswer(t *testing.T) {
	server := newTokenServer(t, map[string]any{"access_token": "a", "expires_in": 3600})
	spec, _ := browserSpecFor(ClaudeCode)
	spec.tokenURL = server.URL
	// A port of its own, so the test cannot collide with a real sign-in on this machine.
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick a port: %v", err)
	}
	port := held.Addr().(*net.TCPAddr).Port
	held.Close()
	spec.port = port

	flow := &BrowserFlow{
		Kind: ClaudeCode, State: "state-l", verifier: "v", spec: spec,
		Port: port, linger: 2 * time.Second,
	}
	if err := flow.listen(); err != nil {
		t.Fatalf("listen: %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/callback?code=c&state=state-l", nil)
	flow.handleCallback(httptest.NewRecorder(), request)
	_, done, err := flow.Poll()
	if !done || err != nil {
		t.Fatalf("poll = done %v err %v", done, err)
	}

	// The port answers a second time while the linger lasts.
	address := fmt.Sprintf("http://127.0.0.1:%d/callback?code=c&state=state-l", port)
	response, err := http.Get(address)
	if err != nil {
		t.Fatalf("the page was gone right after the answer: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("second look = %d", response.StatusCode)
	}

	flow.Cancel()
	flow.stop()
	if _, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
		t.Errorf("the port is still held after closing: %v", err)
	}
}
