package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/mnfst/llm-gateway/internal/vault"
)

// Refresher keeps exactly one usable access token per connection in flight.
//
// The problem it solves is not "refresh a token" — it is "forty requests arrive in the same
// millisecond on a token that has two seconds left". Refreshing per request would spend the
// refresh token forty times; most vendors rotate it, so thirty-nine of those attempts would
// present a token the first one already invalidated. That is the failure that signs a user out
// of their own account, so the refresh is collapsed into one call with singleflight, and every
// waiter gets the result.
//
// Nothing here trusts the clock for correctness: an expiry that looks fresh but that the vendor
// rejects still surfaces as a 401 upstream. The skew is a head start, not a guarantee.
type Refresher struct {
	store  vault.SecretStore
	client *http.Client
	now    func() time.Time
	skew   time.Duration
	group  singleflight.Group

	// cache avoids a vault decrypt and JSON parse on every request. It is keyed by provider id
	// and invalidated by a refresh, not by time, so it can only ever hold a token the vault
	// also holds.
	mu    sync.RWMutex
	cache map[string]Credentials
}

// RefreshSkew is how long before expiry a token is renewed. A minute covers the request that
// would otherwise expire in flight; larger values burn refresh tokens for no benefit.
const RefreshSkew = time.Minute

// NewRefresher returns a refresher reading and writing credentials in the vault.
func NewRefresher(store vault.SecretStore) *Refresher {
	return &Refresher{
		store:  store,
		client: &http.Client{Timeout: 30 * time.Second},
		now:    time.Now,
		skew:   RefreshSkew,
		cache:  map[string]Credentials{},
	}
}

// Token returns a usable access token for a provider, refreshing it first if it is close to
// expiry. API-key providers have nothing to refresh: their "credential" is the key itself.
func (r *Refresher) Token(ctx context.Context, p Provider) (string, error) {
	if p.Kind == KindAPI {
		return r.secret(p)
	}
	credentials, err := r.Credential(ctx, p)
	if err != nil {
		return "", err
	}
	return credentials.AccessToken, nil
}

// Credential returns the full bundle, refreshed when needed.
func (r *Refresher) Credential(ctx context.Context, p Provider) (Credentials, error) {
	if cached, ok := r.cached(p.ID); ok && !cached.Expiring(r.skew) && cached.AccessToken != "" {
		return cached, nil
	}

	value, err, _ := r.group.Do("refresh/"+p.ID, func() (any, error) {
		// Re-read under the group: a request that arrived while another was refreshing must
		// use the result, not repeat the work.
		stored, err := r.load(p)
		if err != nil {
			return Credentials{}, err
		}
		if !stored.Expiring(r.skew) && stored.AccessToken != "" {
			r.remember(p.ID, stored)
			return stored, nil
		}
		refreshed, err := r.refresh(ctx, p, stored)
		if err != nil {
			// A refresh that fails does not discard what is stored: the token may still have
			// seconds left, and a person's plan is better spent than their sign-in thrown
			// away. The caller sees the error and can decide.
			if stored.AccessToken != "" && !stored.Expiring(0) {
				r.remember(p.ID, stored)
				return stored, nil
			}
			return Credentials{}, err
		}
		r.remember(p.ID, refreshed)
		return refreshed, nil
	})
	if err != nil {
		return Credentials{}, err
	}
	return value.(Credentials), nil
}

// Store writes a fresh login result, which is what "Connect" does.
func (r *Refresher) Store(p Provider, credentials Credentials) error {
	if p.Secret == "" {
		return fmt.Errorf("%w: %q has no secret entry", ErrInvalid, p.ID)
	}
	encoded, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	if err := r.store.Set(p.Secret, encoded); err != nil {
		return fmt.Errorf("provider: store credential: %w", err)
	}
	r.remember(p.ID, credentials)
	return nil
}

// Forget drops a cached credential, so revoking one is immediate.
func (r *Refresher) Forget(providerID string) {
	r.mu.Lock()
	delete(r.cache, providerID)
	r.mu.Unlock()
}

func (r *Refresher) cached(providerID string) (Credentials, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	credentials, ok := r.cache[providerID]
	return credentials, ok
}

func (r *Refresher) remember(providerID string, credentials Credentials) {
	r.mu.Lock()
	r.cache[providerID] = credentials
	r.mu.Unlock()
}

func (r *Refresher) load(p Provider) (Credentials, error) {
	raw, err := r.store.Get(p.Secret)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			return Credentials{}, fmt.Errorf("provider: %q has no credential yet; sign in first", p.ID)
		}
		return Credentials{}, err
	}
	// An API key is one opaque string, not a document. Entries written before PutSecret
	// wrapped keys in JSON, and a key set by hand in the vault, both arrive here as a bare
	// value; treating those as unreadable would sign a working connection out on restart.
	if value := trimSpace(raw); len(value) > 0 && value[0] != '{' {
		return Credentials{AccessToken: string(value)}, nil
	}
	var credentials Credentials
	if err := json.Unmarshal(raw, &credentials); err != nil {
		return Credentials{}, fmt.Errorf("provider: %q has an unreadable credential: %w", p.ID, err)
	}
	return credentials, nil
}

func (r *Refresher) refresh(ctx context.Context, p Provider, stored Credentials) (Credentials, error) {
	if p.OAuth == nil {
		return Credentials{}, fmt.Errorf("%w: %q is not an OAuth connection", ErrInvalid, p.ID)
	}
	if stored.RefreshToken == "" {
		return Credentials{}, fmt.Errorf("provider: %q has no refresh token; sign in again", p.ID)
	}
	cfg := *p.OAuth
	if cfg.TokenURL == "" {
		return Credentials{}, fmt.Errorf("%w: %q has no token URL", ErrInvalid, p.ID)
	}
	params := map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": stored.RefreshToken,
		"client_id":     cfg.ClientID,
	}
	if cfg.ClientSecret != "" {
		params["client_secret"] = cfg.ClientSecret
	}
	if len(cfg.Scopes) > 0 {
		params["scope"] = joinScopes(cfg.Scopes)
	}

	fresh, err := tokenRequest(ctx, r.client, cfg, params)
	if err != nil {
		return Credentials{}, fmt.Errorf("provider: %q could not renew its token: %w", p.ID, err)
	}
	// A vendor that does not rotate the refresh token answers without one; keeping the old one
	// is what makes the next refresh possible.
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = stored.RefreshToken
	}
	if fresh.Account == "" {
		fresh.Account = stored.Account
	}
	if err := r.Store(p, fresh); err != nil {
		return Credentials{}, err
	}
	return fresh, nil
}

// secret reads a non-refreshable credential (an API key or subscription token) as a string.
func (r *Refresher) secret(p Provider) (string, error) {
	if value, ok := r.cached(p.ID); ok && value.AccessToken != "" {
		return value.AccessToken, nil
	}
	raw, err := r.store.Get(p.Secret)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			return "", fmt.Errorf("provider: %q has no credential yet", p.ID)
		}
		return "", err
	}
	// A key stored as a JSON bundle is read as one; a bare key is used as it is, because
	// that is how it was pasted.
	var credentials Credentials
	if json.Unmarshal(raw, &credentials) == nil && credentials.AccessToken != "" {
		r.remember(p.ID, credentials)
		return credentials.AccessToken, nil
	}
	key := string(trimSpace(raw))
	if key == "" {
		return "", fmt.Errorf("provider: %q has an empty credential", p.ID)
	}
	r.remember(p.ID, Credentials{AccessToken: key})
	return key, nil
}

// PutSecret stores a bare key or token, which is what pasting one does.
func (r *Refresher) PutSecret(p Provider, value string) error {
	if value == "" {
		return errors.New("provider: empty credential")
	}
	// The stored form is the same document Store writes. A bare string worked in memory but
	// turned into "unreadable credential" on the next start, because load expects JSON.
	encoded, err := json.Marshal(Credentials{AccessToken: value})
	if err != nil {
		return err
	}
	if err := r.store.Set(p.Secret, encoded); err != nil {
		return fmt.Errorf("provider: store credential: %w", err)
	}
	r.remember(p.ID, Credentials{AccessToken: value})
	return nil
}

func trimSpace(raw []byte) []byte {
	start, end := 0, len(raw)
	for start < end && (raw[start] == ' ' || raw[start] == '\n' || raw[start] == '\r' || raw[start] == '\t') {
		start++
	}
	for end > start && (raw[end-1] == ' ' || raw[end-1] == '\n' || raw[end-1] == '\r' || raw[end-1] == '\t') {
		end--
	}
	return raw[start:end]
}

func joinScopes(scopes []string) string {
	out := ""
	for i, scope := range scopes {
		if i > 0 {
			out += " "
		}
		out += scope
	}
	return out
}
