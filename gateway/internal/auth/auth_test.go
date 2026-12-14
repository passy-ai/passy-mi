package auth

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "keys.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// Criterion: the key format is what the spec says, and anything else is refused before a
// database read.
func TestTokenFormat(t *testing.T) {
	token, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token.Lookup) != 8 || len(token.Secret) != 32 {
		t.Fatalf("lookup=%d secret=%d, want 8 and 32", len(token.Lookup), len(token.Secret))
	}
	if !strings.HasPrefix(token.Raw, "vk-") {
		t.Fatalf("token %q does not start with vk-", token.Raw)
	}
	if len(hash) != 32 {
		t.Fatalf("hash is %d bytes, want 32", len(hash))
	}
	parsed, err := ParseToken(token.Raw)
	if err != nil {
		t.Fatalf("minted token does not parse: %v", err)
	}
	if parsed.Lookup != token.Lookup || parsed.Secret != token.Secret {
		t.Fatalf("parse lost half the token: %+v", parsed)
	}

	for _, bad := range []string{
		"",
		"vk-",
		"me_abc",
		"vk-short-x",
		"vk-12345678-", // empty secret
		"vk-12345678-" + strings.Repeat("A", 31),
		"vk-12345678-" + strings.Repeat("A", 33),
		"vk-abcdefgh-" + strings.Repeat("A", 32), // 8 chars but not hex
	} {
		if _, err := ParseToken(bad); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%q parsed as a virtual key (%v)", bad, err)
		}
	}
}

// Criterion: verification accepts the minted key and nothing else.
func TestVerifyRoundTrip(t *testing.T) {
	store := openStore(t)
	raw, key, err := store.Create("laptop", Policy{})
	if err != nil {
		t.Fatal(err)
	}
	verified, err := store.Verify(raw)
	if err != nil {
		t.Fatalf("the key it just minted does not verify: %v", err)
	}
	if verified.Lookup != key.Lookup || verified.Name != "laptop" {
		t.Fatalf("verified = %+v", verified)
	}

	wrongSecret := raw[:len(raw)-1] + map[bool]string{true: "a", false: "b"}[strings.HasSuffix(raw, "a")]
	if _, err := store.Verify(wrongSecret); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a wrong secret verified: %v", err)
	}
	if _, err := store.Verify("vk-deadbeef-" + strings.Repeat("A", 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown lookup verified: %v", err)
	}
	if _, err := store.Verify("nonsense"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("nonsense was not refused as malformed: %v", err)
	}
}

// Criterion: the plaintext key never reaches the database. A backup of the file is not a set
// of working keys.
func TestOnlyTheHashIsStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := store.Create("ci", Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// A checkpointed WAL still lives in the main file after Close; scan everything in the
	// directory so a stray -wal cannot hide the key either.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	secret := raw[len("vk-")+9:]
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(path), entry.Name()))
		if err != nil {
			continue
		}
		if bytes.Contains(data, []byte(raw)) {
			t.Fatalf("%s contains the plaintext key", entry.Name())
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("%s contains the secret half of the key", entry.Name())
		}
	}
}

// Criterion: a disabled key is refused, and revoking one removes it for good.
func TestDisableAndRevoke(t *testing.T) {
	store := openStore(t)
	raw, key, err := store.Create("temp", Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetDisabled(key.Lookup, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(raw); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a disabled key verified: %v", err)
	}
	if err := store.SetDisabled(key.Lookup, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(raw); err != nil {
		t.Fatalf("re-enabled key did not verify: %v", err)
	}
	if err := store.Revoke(key.Lookup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Verify(raw); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked key verified: %v", err)
	}
	if keys, err := store.List(); err != nil || len(keys) != 0 {
		t.Fatalf("revoked key is still listed: %v %v", keys, err)
	}
}

// Criterion: request quotas are enforced per window, and the window rolls.
func TestRequestQuotaWindow(t *testing.T) {
	store := openStore(t)
	clock := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }

	_, key, err := store.Create("plan", Policy{Requests: 2, WindowSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := store.Admit(key, "claude-sonnet"); err != nil {
			t.Fatalf("request %d refused: %v", i+1, err)
		}
		if err := store.Charge(key.Lookup, 0, 10); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Admit(key, "claude-sonnet"); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("third request in the same hour was admitted: %v", err)
	}

	// An hour and a second later the window has rolled.
	clock = clock.Add(3601 * time.Second)
	if err := store.Admit(key, "claude-sonnet"); err != nil {
		t.Fatalf("the window did not roll: %v", err)
	}
}

// Criterion: a spend cap is hard, and the error names the number.
func TestSpendCap(t *testing.T) {
	store := openStore(t)
	_, key, err := store.Create("api", Policy{SpendCapUSD: 0.02})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Admit(key, "gpt-6"); err != nil {
		t.Fatal(err)
	}
	if err := store.Charge(key.Lookup, 0.02, 100); err != nil {
		t.Fatal(err)
	}
	err = store.Admit(key, "gpt-6")
	if !errors.Is(err, ErrBudgetExhausted) || !strings.Contains(err.Error(), "0.02") {
		t.Fatalf("spend cap error = %v, want ErrBudgetExhausted naming 0.02", err)
	}
}

// Criterion: the model allowlist is enforced before anything upstream happens.
func TestModelAllowlist(t *testing.T) {
	store := openStore(t)
	_, key, err := store.Create("readme", Policy{Models: []string{"claude-haiku", "gpt-6"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Admit(key, "claude-haiku"); err != nil {
		t.Fatalf("allowed model refused: %v", err)
	}
	if err := store.Admit(key, "opus-4"); !errors.Is(err, ErrModelNotAllowed) {
		t.Fatalf("a model outside the allowlist was admitted: %v", err)
	}
}

// Criterion: the panic switch refuses everything, with no key lookup at all.
func TestPanicSwitchRefusesEverything(t *testing.T) {
	store := openStore(t)
	raw, _, err := store.Create("reader", Policy{})
	if err != nil {
		t.Fatal(err)
	}
	gate := NewGate(log.New(io.Discard, "", 0))
	hit := false
	handler := gate.Wrap(store, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		if _, ok := KeyFrom(r.Context()); !ok {
			t.Error("the verified key is not on the context")
		}
		w.WriteHeader(http.StatusOK)
	}))

	call := func(bearer string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	if got := call(raw).Code; got != http.StatusOK || !hit {
		t.Fatalf("a valid key was refused: %d", got)
	}
	hit = false
	gate.Pause()
	if !gate.Paused() {
		t.Fatal("Pause did not take")
	}
	recorder := call(raw)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("paused traffic answered %d, want 503", recorder.Code)
	}
	if recorder.Header().Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}
	if hit {
		t.Fatal("the handler ran while paused")
	}
	gate.Resume()
	if got := call(raw).Code; got != http.StatusOK {
		t.Fatalf("traffic did not resume: %d", got)
	}
}

// Criterion: a missing or wrong key is 401, and the header shapes clients actually send both
// work.
func TestGateAcceptsBothHeaderShapes(t *testing.T) {
	store := openStore(t)
	raw, _, err := store.Create("sdk", Policy{})
	if err != nil {
		t.Fatal(err)
	}
	gate := NewGate(log.New(io.Discard, "", 0))
	handler := gate.Wrap(store, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name   string
		header string
		value  string
		want   int
	}{
		{"bearer", "Authorization", "Bearer " + raw, http.StatusOK},
		{"x-api-key", "X-Api-Key", raw, http.StatusOK},
		{"missing", "", "", http.StatusUnauthorized},
		{"wrong", "Authorization", "Bearer vk-00000000-" + strings.Repeat("z", 32), http.StatusUnauthorized},
		{"scheme", "Authorization", "Basic " + raw, http.StatusUnauthorized},
	}
	for _, c := range cases {
		request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if c.header != "" {
			request.Header.Set(c.header, c.value)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != c.want {
			t.Fatalf("%s: status %d, want %d", c.name, recorder.Code, c.want)
		}
	}
}

// Criterion: refusals map to the statuses a client can act on.
func TestStatusFor(t *testing.T) {
	cases := map[error]int{
		nil:                http.StatusOK,
		ErrPaused:          http.StatusServiceUnavailable,
		ErrModelNotAllowed: http.StatusForbidden,
		ErrBudgetExhausted: http.StatusPaymentRequired,
		ErrMalformed:       http.StatusUnauthorized,
		ErrNotFound:        http.StatusUnauthorized,
		errors.New("boom"): http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := StatusFor(err); got != want {
			t.Fatalf("StatusFor(%v) = %d, want %d", err, got, want)
		}
	}
}
