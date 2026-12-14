package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDevice is one provider's sign-in server, answering the way GitHub's, xAI's and
// Kimi's do: a code first, then a token endpoint that says "pending" until the person has
// entered it.
type fakeDevice struct {
	polls      atomic.Int32
	pending    int32
	access     string
	refresh    string
	idToken    string
	failWith   string
	user       string
	copilot    string
	seenScopes string
}

func (f *fakeDevice) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		f.seenScopes = r.FormValue("scope")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":      "dev-1",
			"user_code":        "ABCD-1234",
			"verification_uri": "https://example.test/device",
			"expires_in":       900,
			"interval":         5,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			if got := r.FormValue("device_code"); got != "dev-1" {
				t.Errorf("device_code = %q", got)
			}
			if f.failWith != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": f.failWith})
				return
			}
			if f.polls.Add(1) <= f.pending {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  f.access,
				"refresh_token": f.refresh,
				"expires_in":    3600,
				"id_token":      f.idToken,
			})
		case "refresh_token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fresh", "expires_in": 3600})
		default:
			t.Errorf("grant_type = %q", r.FormValue("grant_type"))
		}
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"login": f.user, "email": "ignored@example.test"})
	})
	mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("authorization"); got != "Bearer "+f.access {
			t.Errorf("session auth = %q", got)
		}
		// GitHub answers 403 to this route for a signed-in account with Copilot unless the
		// request says which editor it is: these three are the identity it checks.
		if got := r.Header.Get("Copilot-Integration-Id"); got != "vscode-chat" {
			t.Errorf("integration id = %q", got)
		}
		if r.Header.Get("Editor-Version") == "" || r.Header.Get("Editor-Plugin-Version") == "" {
			t.Errorf("editor headers missing: %v", r.Header)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      f.copilot,
			"expires_at": time.Now().Add(30 * time.Minute).Unix(),
		})
	})
	mux.HandleFunc("/discovery", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_authorization_endpoint": base + "/device",
			"token_endpoint":                base + "/token",
			"userinfo_endpoint":             base + "/user",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// redirectDevice points every endpoint this package talks to at the fake. The endpoints are
// variables precisely so this is possible without the internet.
func redirectDevice(t *testing.T, srv *httptest.Server) {
	t.Helper()
	saved := []*string{
		&kimiDeviceURL, &kimiTokenURL, &metaDeviceURL, &metaTokenURL,
		&copilotDeviceURL, &copilotTokenURL, &copilotUserURL, &copilotSessionURL,
		&grokDiscoveryURL,
	}
	values := make([]string, len(saved))
	for i, p := range saved {
		values[i] = *p
	}
	t.Cleanup(func() {
		for i, p := range saved {
			*p = values[i]
		}
	})
	for _, p := range saved {
		*p = srv.URL + "/device"
	}
	kimiTokenURL = srv.URL + "/token"
	metaTokenURL = srv.URL + "/token"
	copilotTokenURL = srv.URL + "/token"
	copilotUserURL = srv.URL + "/user"
	copilotSessionURL = srv.URL + "/session"
	grokDiscoveryURL = srv.URL + "/discovery"
}

func jwtToken(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(claims)
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

// Criterion: a device sign-in reports "pending" without failing, then hands back a
// credential whose account is readable — that is the whole flow the panel draws.
func TestDeviceLoginGoesPendingThenReturnsAnAccount(t *testing.T) {
	fake := &fakeDevice{
		pending: 1,
		access:  "at",
		refresh: "rt",
		idToken: jwtToken(map[string]any{"email": "me@example.dog"}),
	}
	srv := fake.server(t)
	redirectDevice(t, srv)

	ctx := context.Background()
	start, err := StartDevice(ctx, Kimi)
	if err != nil {
		t.Fatal(err)
	}
	if start.UserCode != "ABCD-1234" || start.VerifyURL == "" {
		t.Fatalf("start = %+v", start)
	}
	if start.Interval < 5*time.Second {
		t.Fatalf("interval = %v", start.Interval)
	}
	if _, err := PollDevice(ctx, start); !errors.Is(err, ErrDevicePending) {
		t.Fatalf("first poll err = %v", err)
	}
	credential, err := PollDevice(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "at" || credential.Refresh != "rt" {
		t.Fatalf("credential = %+v", credential)
	}
	if credential.Account != "me@example.dog" {
		t.Fatalf("account = %q", credential.Account)
	}
	if credential.Kind != Kimi {
		t.Fatalf("kind = %q", credential.Kind)
	}
}

// Criterion: when GitHub refuses the Copilot exchange it says why, and the gateway repeats
// that sentence. A bare "403" sent people looking for a bug in this gateway instead of at
// their seat.
func TestCopilotRefusalCarriesGitHubReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		// The shape GitHub really answers with when the account has no seat.
		_, _ = w.Write([]byte(`{"error_details":{"message":"No access to GitHub Copilot found."},` +
			`"notification_id":"no_copilot_access","title":"Sign up for GitHub Copilot"}`))
	}))
	t.Cleanup(srv.Close)
	saved := copilotSessionURL
	t.Cleanup(func() { copilotSessionURL = saved })
	copilotSessionURL = srv.URL

	_, err := copilotSession(context.Background(), "gh-token", "")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "No access to GitHub Copilot found.") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "{") {
		t.Fatalf("the refusal printed JSON at the reader: %v", err)
	}
}

// Criterion: the three ways a device flow can end badly are told apart, because the panel
// says a different sentence for each.
func TestDeviceLoginNamesWhyItStopped(t *testing.T) {
	for name, want := range map[string]error{
		"access_denied": ErrDeviceDenied,
		"expired_token": ErrDeviceExpired,
		"slow_down":     ErrDeviceSlowDown,
	} {
		t.Run(name, func(t *testing.T) {
			srv := (&fakeDevice{failWith: name}).server(t)
			redirectDevice(t, srv)
			ctx := context.Background()
			start, err := StartDevice(ctx, Meta)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := PollDevice(ctx, start); !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v", err, want)
			}
		})
	}
}

// Criterion: Copilot's GitHub token is not a Copilot token. The exchange happens once, and
// the stored credential is the one the endpoint will accept.
func TestDeviceLoginExchangesACopilotToken(t *testing.T) {
	fake := &fakeDevice{access: "gho_github", user: "octocat", copilot: "copilot-token"}
	srv := fake.server(t)
	redirectDevice(t, srv)

	ctx := context.Background()
	start, err := StartDevice(ctx, Copilot)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := PollDevice(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "copilot-token" {
		t.Fatalf("access = %q", credential.Access)
	}
	if credential.Refresh != "gho_github" {
		t.Fatalf("refresh = %q", credential.Refresh)
	}
	if credential.Account != "octocat" {
		t.Fatalf("account = %q", credential.Account)
	}
	if !credential.Expires.After(time.Now()) {
		t.Fatalf("expires = %v", credential.Expires)
	}
}

// Criterion: Grok has no fixed endpoints — its sign-in is discovered. The discovered token
// endpoint is the one that is polled, not the hardcoded one.
func TestDeviceLoginDiscoversGrokEndpoints(t *testing.T) {
	fake := &fakeDevice{access: "at", idToken: jwtToken(map[string]any{"email": "grok@example.dog"})}
	srv := fake.server(t)
	redirectDevice(t, srv)

	ctx := context.Background()
	start, err := StartDevice(ctx, Grok)
	if err != nil {
		t.Fatal(err)
	}
	if start.TokenURL != srv.URL+"/token" {
		t.Fatalf("token url = %q", start.TokenURL)
	}
	if start.Discovery != srv.URL+"/user" {
		t.Fatalf("userinfo = %q", start.Discovery)
	}
	credential, err := PollDevice(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if credential.Account != "grok@example.dog" {
		t.Fatalf("account = %q", credential.Account)
	}
}

// Criterion: a refreshed device login stays the same kind and keeps its account. A refresh
// that returned a Claude-shaped credential would route a Kimi plan to Anthropic.
func TestDeviceRefreshKeepsKindAndAccount(t *testing.T) {
	srv := (&fakeDevice{}).server(t)
	redirectDevice(t, srv)

	refreshed, err := Refresh(Credential{Kind: Kimi, Access: "old", Refresh: "rt", Account: "me@example.dog"})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Access != "fresh" || refreshed.Kind != Kimi || refreshed.Account != "me@example.dog" {
		t.Fatalf("refreshed = %+v", refreshed)
	}
}

func TestDeviceLoginRefusesAnUnknownProvider(t *testing.T) {
	if _, err := StartDevice(context.Background(), Kind("nope")); !errors.Is(err, ErrDeviceUnsupported) {
		t.Fatalf("err = %v", err)
	}
	if Discoverable(Kind("nope")) {
		t.Fatal("an unknown kind reported a device sign-in")
	}
}
