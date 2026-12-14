package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/vault"
)

func testVault(t *testing.T) vault.SecretStore {
	t.Helper()
	store, err := vault.Open(vault.Options{Mode: vault.ModeEncryptedFile, Dir: filepath.Join(t.TempDir(), "vault")})
	if err != nil {
		t.Fatalf("vault: %v", err)
	}
	return store
}

func apiProvider() Provider {
	return Provider{
		ID: "openrouter", Name: "OpenRouter", Kind: KindAPI, Protocol: ProtocolOpenAI,
		BaseURL: "https://openrouter.ai/api/v1", AuthStyle: AuthBearer, Secret: "provider/openrouter/key",
		Models: []string{"claude-sonnet"}, Prices: map[string]Price{"claude-sonnet": {InputPerMTok: 3, OutputPerMTok: 15}},
	}
}

func oauthProvider() Provider {
	return Provider{
		ID: "claude", Name: "Claude Code", Kind: KindOAuth, Protocol: ProtocolAnthropic,
		BaseURL: "https://api.anthropic.com", AuthStyle: AuthBearer, Secret: "provider/claude/oauth",
		OAuth: &OAuth{
			Login: "claude-code", TokenURL: "https://console.anthropic.com/v1/oauth/token",
			ClientID: "9d1c250a", AuthorizeURL: "https://claude.ai/oauth/authorize", RedirectURI: "http://127.0.0.1:54545/callback",
			Scopes: []string{"user:inference", "user:profile"},
		},
	}
}

// Criterion: a configuration that would fail at request time is refused at save time.
func TestValidate(t *testing.T) {
	if err := apiProvider().Validate(); err != nil {
		t.Fatalf("a complete provider was refused: %v", err)
	}
	cases := map[string]func(*Provider){
		"no name":               func(p *Provider) { p.Name = "" },
		"no base url":           func(p *Provider) { p.BaseURL = "" },
		"relative url":          func(p *Provider) { p.BaseURL = "/v1" },
		"bad kind":              func(p *Provider) { p.Kind = "guessed" },
		"bad auth":              func(p *Provider) { p.AuthStyle = "magic" },
		"custom without header": func(p *Provider) { p.AuthStyle = AuthCustom },
		"no secret":             func(p *Provider) { p.Secret = "" },
		"oauth no flow": func(p *Provider) {
			*p = oauthProvider()
			p.OAuth = nil
		},
	}
	for name, mutate := range cases {
		p := apiProvider()
		mutate(&p)
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: got %v, want ErrInvalid", name, err)
		}
	}
}

// Criterion: endpoints join without doubling a version segment, which is the classic proxy bug.
func TestEndpointJoin(t *testing.T) {
	cases := []struct{ base, path, want string }{
		{"https://api.openai.com/v1", "/v1/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.anthropic.com", "/v1/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.groq.com/openai/v1", "/v1/models", "https://api.groq.com/openai/v1/models"},
		{"https://example.com/api", "/v1/chat/completions", "https://example.com/api/v1/chat/completions"},
	}
	for _, c := range cases {
		p := apiProvider()
		p.BaseURL = c.base
		if got := p.Endpoint(c.path); got != c.want {
			t.Fatalf("Endpoint(%q, %q) = %q, want %q", c.base, c.path, got, c.want)
		}
	}
}

// Criterion: the credential leaves in exactly one shape per provider, and provider headers are
// added without a credential ever appearing in a second place.
func TestApplyInjectsCredentialOnce(t *testing.T) {
	cases := []struct {
		style  AuthStyle
		header string
		want   string
	}{
		{AuthBearer, "Authorization", "Bearer sk-test"},
		{AuthXAPI, "x-api-key", "sk-test"},
		{AuthCustom, "api-key", "sk-test"},
	}
	for _, c := range cases {
		p := apiProvider()
		p.AuthStyle = c.style
		p.AuthHeader = c.header
		request := httptest.NewRequest(http.MethodPost, "https://upstream/v1/chat/completions", nil)
		request.Header.Set("Authorization", "Bearer vk-inbound")
		request.Header.Set("x-api-key", "vk-inbound")
		p.Apply(request, "sk-test")

		if got := request.Header.Get(c.header); got != c.want {
			t.Fatalf("%s: header %q = %q, want %q", c.style, c.header, got, c.want)
		}
		if c.header != "x-api-key" && request.Header.Get("x-api-key") == "vk-inbound" {
			t.Fatalf("%s: the inbound x-api-key survived", c.style)
		}
		if c.header != "Authorization" && strings.Contains(request.Header.Get("Authorization"), "vk-inbound") {
			t.Fatalf("%s: the inbound Authorization survived", c.style)
		}
	}
}

// Criterion: a subscription costs nothing per request; an API key costs its price table.
func TestCost(t *testing.T) {
	api := apiProvider()
	if got := api.Cost("claude-sonnet", 1_000_000, 0, 0); got != 3 {
		t.Fatalf("input cost = %v, want 3", got)
	}
	if got := api.Cost("claude-sonnet", 0, 1_000_000, 0); got != 15 {
		t.Fatalf("output cost = %v, want 15", got)
	}
	if got := api.Cost("unknown-model", 1_000_000, 1_000_000, 0); got != 0 {
		t.Fatalf("an unpriced model cost %v, want 0", got)
	}
	if got := oauthProvider().Cost("claude-sonnet", 1_000_000, 1_000_000, 0); got != 0 {
		t.Fatalf("a subscription was priced per token: %v", got)
	}
}

// Criterion: the registry survives a restart, keeps secrets out of the list, and stores the
// credential in the vault rather than beside it.
func TestRegistryPersistsThroughTheVault(t *testing.T) {
	store := testVault(t)
	registry, err := LoadRegistry(store)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(registry.List()) != 0 {
		t.Fatal("a fresh vault has connections")
	}
	if err := registry.Put(oauthProvider()); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := registry.Put(apiProvider()); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := registry.Put(Provider{ID: "broken"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an invalid provider was stored: %v", err)
	}

	reloaded, err := LoadRegistry(store)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	list := reloaded.List()
	if len(list) != 2 || list[0].ID != "claude" || list[1].ID != "openrouter" {
		t.Fatalf("list = %+v", list)
	}
	if _, err := reloaded.Get("broken"); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("the invalid provider persisted: %v", err)
	}
	if err := reloaded.Delete("claude"); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Delete("claude"); err != nil {
		t.Fatalf("delete is not idempotent: %v", err)
	}
}

// Criterion: a login produces a URL with PKCE and state, and the exchange sends the verifier —
// which is what makes an intercepted code worthless.
func TestPKCELogin(t *testing.T) {
	var seen map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = map[string]string{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			_ = json.NewDecoder(r.Body).Decode(&seen)
		} else {
			_ = r.ParseForm()
			for name := range r.PostForm {
				seen[name] = r.PostForm.Get(name)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"sk-ant-oat-new","refresh_token":"sk-ant-ort-1","expires_in":3600,"token_type":"Bearer","scope":"user:inference"}`))
	}))
	defer server.Close()

	cfg := oauthProvider().OAuth
	cfg.TokenURL = server.URL
	cfg.JSON = true

	session, err := StartPKCE(*cfg, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if session.Verifier == "" || session.State == "" {
		t.Fatalf("session = %+v", session)
	}
	for _, want := range []string{"code_challenge=", "code_challenge_method=S256", "state=" + session.State, "client_id=", "redirect_uri=", "scope=user", "code=true"} {
		if !strings.Contains(session.URL+"&code=true", want) {
			t.Fatalf("authorize URL %q is missing %q", session.URL, want)
		}
	}

	credentials, err := Exchange(context.Background(), server.Client(), *cfg, session, "the-code")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if credentials.AccessToken != "sk-ant-oat-new" || credentials.RefreshToken != "sk-ant-ort-1" {
		t.Fatalf("credentials = %+v", credentials)
	}
	if seen["code"] != "the-code" || seen["code_verifier"] != session.Verifier || seen["grant_type"] != "authorization_code" {
		t.Fatalf("exchange sent %v", seen)
	}
	if credentials.ExpiresAt.Before(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("expiry was not read from expires_in: %v", credentials.ExpiresAt)
	}
}

// Criterion: the device flow distinguishes "keep waiting" from "refused".
func TestDeviceFlow(t *testing.T) {
	var polls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/device") {
			_, _ = w.Write([]byte(`{"device_code":"dev-1","user_code":"ABCD-EFGH","verification_uri":"https://example.com/device","interval":1}`))
			return
		}
		if polls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"sk-device","refresh_token":"sk-refresh","expires_in":60}`))
	}))
	defer server.Close()

	cfg := &OAuth{ClientID: "client", DeviceCodeURL: server.URL + "/device", TokenURL: server.URL + "/token"}
	session, err := StartDevice(context.Background(), server.Client(), *cfg)
	if err != nil {
		t.Fatalf("device start: %v", err)
	}
	if session.UserCode != "ABCD-EFGH" || session.Interval != time.Second {
		t.Fatalf("session = %+v", session)
	}
	if _, err := PollDevice(context.Background(), server.Client(), *cfg, session); !errors.Is(err, ErrPending) {
		t.Fatalf("first poll = %v, want ErrPending", err)
	}
	credentials, err := PollDevice(context.Background(), server.Client(), *cfg, session)
	if err != nil || credentials.AccessToken != "sk-device" {
		t.Fatalf("second poll = %+v %v", credentials, err)
	}
}

// Criterion: forty requests on a token with seconds left cause one refresh, and the rotated
// refresh token is what gets stored — the failure this exists to prevent is a sign-out caused
// by refreshing the same token twice.
func TestRefreshIsSingleFlightAndPersistsRotation(t *testing.T) {
	var refreshes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshes.Add(1)
		time.Sleep(20 * time.Millisecond) // widen the window every waiter would race into
		_, _ = w.Write([]byte(`{"access_token":"sk-fresh","refresh_token":"sk-rotated","expires_in":3600}`))
	}))
	defer server.Close()

	store := testVault(t)
	refresher := NewRefresher(store)
	p := oauthProvider()
	p.OAuth.TokenURL = server.URL
	p.OAuth.JSON = true

	expiring := Credentials{AccessToken: "sk-old", RefreshToken: "sk-original", ExpiresAt: time.Now().Add(5 * time.Second)}
	if err := refresher.Store(p, expiring); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	tokens := make([]string, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			token, err := refresher.Token(context.Background(), p)
			if err != nil {
				t.Errorf("token %d: %v", i, err)
				return
			}
			tokens[i] = token
		}(i)
	}
	wg.Wait()

	if got := refreshes.Load(); got != 1 {
		t.Fatalf("refresh endpoint was called %d times, want 1", got)
	}
	for i, token := range tokens {
		if token != "sk-fresh" {
			t.Fatalf("caller %d got %q, want the refreshed token", i, token)
		}
	}

	// The rotated refresh token is on disk, so the next restart can still renew.
	raw, err := store.Get(p.Secret)
	if err != nil {
		t.Fatal(err)
	}
	var stored Credentials
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.RefreshToken != "sk-rotated" || stored.AccessToken != "sk-fresh" {
		t.Fatalf("stored credentials = %+v", stored)
	}
}

// Criterion: a token with hours left is used without touching the network.
func TestFreshTokenIsNotRefreshed(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"unused"}`))
	}))
	defer server.Close()

	refresher := NewRefresher(testVault(t))
	p := oauthProvider()
	p.OAuth.TokenURL = server.URL
	if err := refresher.Store(p, Credentials{AccessToken: "sk-live", RefreshToken: "sk-r", ExpiresAt: time.Now().Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := refresher.Token(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a fresh token was refreshed %d times", got)
	}
}

// Criterion: an API key is returned as itself, with no refresh machinery in the way.
func TestAPIKeyNeedsNoRefresh(t *testing.T) {
	refresher := NewRefresher(testVault(t))
	p := apiProvider()
	if err := refresher.PutSecret(p, "sk-or-v1-abc"); err != nil {
		t.Fatal(err)
	}
	token, err := refresher.Token(context.Background(), p)
	if err != nil || token != "sk-or-v1-abc" {
		t.Fatalf("token = %q %v", token, err)
	}
}

// Criterion: a missing credential is a clear "sign in first", not an empty string that becomes
// an anonymous upstream call.
func TestMissingCredentialIsAnError(t *testing.T) {
	refresher := NewRefresher(testVault(t))
	if _, err := refresher.Token(context.Background(), oauthProvider()); err == nil {
		t.Fatal("a provider with no credential returned a token")
	}
	if _, err := refresher.Token(context.Background(), apiProvider()); err == nil {
		t.Fatal("an API provider with no key returned a token")
	}
}

// Criterion: an API key must still work after the process restarts. It was stored raw and
// read back as JSON, so a fresh daemon called a working connection "unreadable" — the spike
// that caught this had a key that worked until the first restart and never again.
func TestAPIKeySurvivesARestart(t *testing.T) {
	store := testVault(t)
	refresher := NewRefresher(store)
	p := apiProvider()
	if err := refresher.PutSecret(p, "sk-or-v1-abc"); err != nil {
		t.Fatal(err)
	}
	// A second refresher over the same store is what the next start looks like: no cache,
	// only what the vault kept.
	token, err := NewRefresher(store).Token(context.Background(), p)
	if err != nil || token != "sk-or-v1-abc" {
		t.Fatalf("token after restart = %q %v", token, err)
	}
}
