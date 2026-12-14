package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Subscriptions are the other half of a gateway's credentials.
//
// An API key is a string you paste. A subscription is a login that already exists on this
// machine — Claude Max, ChatGPT Plus, a Google AI plan — kept by the CLI that signed in.
// Those are not interchangeable: the key rides in an Authorization header and nothing else,
// while a subscription token is only accepted when the request also announces the right
// beta flag, account id, and originator.
//
// So a subscription connection stores the CLI's credential (in the Keychain, as JSON), and
// this file refreshes it when it ages out and applies the headers its provider expects.

// subscriptionKinds is what each catalogue slug can be reached by. One provider, several
// login flavours: Claude is reachable from Claude Code, Gemini from Gemini CLI.
var subscriptionKinds = map[string]oauth.Kind{
	"anthropic": oauth.ClaudeCode,
	"openai":    oauth.Codex,
	"gemini":    oauth.GeminiCLI,
}

// credentialHeader marks the connection as a subscription in the reads the panel shows.
func subscriptionKindFor(slug string) (oauth.Kind, bool) {
	kind, ok := subscriptionKinds[strings.ToLower(slug)]
	return kind, ok
}

// refreshLocks keeps two concurrent requests from refreshing the same login at once: the
// second would spend a refresh token the first had already rotated.
var refreshLocks sync.Map

// The CLI owns the login, so the CLI is the source of truth.
//
// A copy we keep is a copy that goes stale: the CLI refreshes its own token in the background,
// and the moment it does, our stored copy is a token the provider has already rotated — the
// failure that signs a person out of their own tool. So the CLI's store is read first, on a
// short leash (one stat/Keychain read every few seconds at most), and our copy is the fallback
// for a CLI that is not there.
const cliCredentialTTL = 30 * time.Second

type cliCredentialEntry struct {
	at         time.Time
	credential oauth.Credential
	ok         bool
}

var cliCredentials sync.Map // oauth.Kind -> cliCredentialEntry

// readCLICredential is the CLI's own store. A variable because a test must not read the real
// machine's login: the gateway's own copy is what a machine with no CLI signed in looks like.
var readCLICredential = oauth.Read

// cliCredentialByLogin is cliCredential for a connection that remembers its CLI by the name
// it is stored under. It exists so a reader that has no oauth import can still ask for the
// live credential, and it answers false for a login this build does not know.
func cliCredentialByLogin(login string) (oauth.Credential, bool) {
	credential, err := readCLICredential(oauth.Kind(login))
	// `err == nil` is the whole test, not "a usable token": whose plan this is can be known
	// from a login whose short-lived token has been cleared, and refusing that answer is what
	// left the row showing a catalogue guess. Routing has its own, stricter check --
	// `cliCredential` -- where an empty token really does mean "do not use this".
	return credential, err == nil
}

func cliCredential(kind oauth.Kind) (oauth.Credential, bool) {
	if cached, hit := cliCredentials.Load(kind); hit {
		entry := cached.(cliCredentialEntry)
		if time.Since(entry.at) < cliCredentialTTL {
			return entry.credential, entry.ok
		}
	}
	credential, err := readCLICredential(kind)
	entry := cliCredentialEntry{at: time.Now(), credential: credential, ok: err == nil && credential.Access != ""}
	cliCredentials.Store(kind, entry)
	return entry.credential, entry.ok
}

// credential returns a usable token for a subscription connection, refreshing it first when
// it is close to expiry.
func (s *Server) credential(provider settings.Provider) (oauth.Credential, error) {
	// The copy stored here answers first while it is fresh. The CLI's copy used to win
	// outright, and a Keychain item holding a token the provider had revoked made every
	// request 401 while the copy in this app still answered — Anthropic accepts a revoked
	// bearer for a model list and refuses it for a message, so no cheap probe settles it.
	// A fresh stored credential is the one this app refreshed itself, so it is the claim to
	// trust; the CLI's is the fallback for a connection this app has not stored.
	if raw, err := s.readSubscription(provider.KeyID); err == nil {
		var stored oauth.Credential
		if json.Unmarshal([]byte(raw), &stored) == nil && stored.Access != "" &&
			!oauth.Expiring(stored, time.Minute) {
			return stored, nil
		}
	}
	if provider.Login != "" {
		if live, ok := cliCredential(oauth.Kind(provider.Login)); ok && !oauth.Expiring(live, time.Minute) {
			// The CLI's login is borrowed only while it is still this connection's account.
			// Two Claude Max seats are two connections; without this check, signing the CLI
			// into the second one silently moved the first one onto it, and the account the
			// person thought they connected stopped being the account that answered.
			// The CLI's copy is preferred because it is the one the CLI keeps fresh — but a
			// copy the provider has revoked is not fresh, it is dead, and preferring it made
			// every request 401 while the credential stored here still answered. So the claim
			// is checked against the provider before it is trusted.
			if sameAccount(provider.Account, live.Account) && s.aliveCached(context.Background(), live) {
				return live, nil
			}
		}
	}

	raw, err := s.readSubscription(provider.KeyID)
	if err != nil {
		return oauth.Credential{}, err
	}
	var credential oauth.Credential
	if err := json.Unmarshal([]byte(raw), &credential); err != nil {
		return oauth.Credential{}, err
	}

	// A credential with no expiry is used as it is: some logins do not say, and refreshing
	// on every request would burn a token per call.
	if !oauth.Expiring(credential, time.Minute) && credential.Access != "" {
		return credential, nil
	}

	lock, _ := refreshLocks.LoadOrStore(provider.KeyID, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()

	// Re-read under the lock: another request may have refreshed while this one waited.
	raw, err = s.readSubscription(provider.KeyID)
	if err == nil {
		_ = json.Unmarshal([]byte(raw), &credential)
		if !oauth.Expiring(credential, time.Minute) && credential.Access != "" {
			return credential, nil
		}
	}

	refreshed, err := oauth.Refresh(credential)
	if err != nil {
		// Hand back what we have. A token that expired thirty seconds ago usually still
		// works, and refusing the request outright turns a refresh hiccup into an outage.
		s.log.Printf("subscription: refresh failed provider=%s err=%v", provider.Name, err)
		// A refused refresh is a login that no longer exists, and the panel can only say so
		// if this is written down: the credential file is still there, so without a flag the
		// row keeps offering a plan that cannot answer.
		if oauth.LoginGone(err) {
			s.noteNeedsLogin(provider.ID, true)
		}
		return credential, nil
	}
	s.noteNeedsLogin(provider.ID, false)

	if encoded, err := json.Marshal(refreshed); err == nil {
		if err := s.writeSubscription(provider.KeyID, string(encoded)); err != nil {
			s.log.Printf("subscription: could not store refreshed credential provider=%s err=%v", provider.Name, err)
		}
	}
	// The settings document carries the expiry so the panel can show "in 3h" without
	// reading a secret.
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == provider.ID {
				if !refreshed.Expires.IsZero() {
					doc.Providers[i].Expires = refreshed.Expires.UTC().Format(time.RFC3339)
				}
				if refreshed.Account != "" {
					doc.Providers[i].Account = refreshed.Account
				}
			}
		}
		return nil
	})
	return refreshed, nil
}

// aliveCache remembers a provider's answer about one token for a minute, so preferring the
// CLI's copy does not cost a network call per request.
var aliveCache sync.Map // token -> loginAliveEntry

func (s *Server) aliveCached(ctx context.Context, credential oauth.Credential) bool {
	if credential.Access == "" {
		return false
	}
	key := credential.Access
	if len(key) > 24 {
		key = key[:24]
	}
	if cached, ok := aliveCache.Load(key); ok {
		entry := cached.(loginAliveEntry)
		if time.Since(entry.at) < time.Minute {
			return entry.alive
		}
	}
	aliveNow := oauth.Alive(ctx, credential)
	aliveCache.Store(key, loginAliveEntry{at: time.Now(), alive: aliveNow})
	return aliveNow
}

// loginAliveCache answers "does this login still work" once a minute per credential. The panel
// asks on every refresh; a provider call per row per press of Refresh would make the tab slow,
// and the answer only changes when somebody signs in or the provider revokes a token.
type loginAliveEntry struct {
	at    time.Time
	alive bool
}

var loginAliveCache sync.Map

// subscriptionAlive asks the provider whether this connection can still answer.
//
// The expiry on a stored login is not evidence: Claude's carried a time seven hours away and
// the provider had already revoked it, so a row green by the file was a plan that answered 401
// every time. This is what the panel reads instead of trusting the document.
func (s *Server) subscriptionAlive(provider settings.Provider) bool {
	if cached, ok := loginAliveCache.Load(provider.KeyID); ok {
		entry := cached.(loginAliveEntry)
		if time.Since(entry.at) < time.Minute {
			return entry.alive
		}
	}
	aliveNow := true
	if credential, err := s.credential(provider); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		aliveNow = oauth.Alive(ctx, credential)
	}
	loginAliveCache.Store(provider.KeyID, loginAliveEntry{at: time.Now(), alive: aliveNow})
	return aliveNow
}

// noteNeedsLogin records that a subscription needs a new sign-in, or that it no longer does.
//
// Written to the document rather than kept in memory so the row says the same thing after a
// restart, and written only on a change so a failing request is not a document write.
func (s *Server) noteNeedsLogin(providerID string, needed bool) {
	if s.cfg.Store == nil {
		return
	}
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == providerID && doc.Providers[i].NeedsLogin != needed {
				doc.Providers[i].NeedsLogin = needed
			}
		}
		return nil
	})
}

// subscriptionLogins is GET /v1/providers/oauth: what this machine already has.
//
// The panel asks before it offers anything, so a plan row can say "found: dev@example.com
// (max)" or "no Claude Code login here" instead of showing a button that fails when pressed.
// Detection is a file read; it costs nothing and reveals nothing.
func (s *Server) subscriptionLogins(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot()
	connected := make(map[string]string, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		if provider.Auth == "oauth" && provider.Login != "" {
			connected[provider.Login] = provider.Account
		}
	}

	found := oauth.Detect()
	rows := make([]map[string]any, 0, len(found))
	for _, login := range found {
		account := login.Account
		if account == "" {
			// The row is about to offer "connect this account", so it has to be able to
			// name it: two seats are told apart by address, and an empty one reads as a
			// login that is not the one already connected.
			if credential, err := readCLICredential(login.Kind); err == nil {
				account = s.loginAccount(r.Context(), credential)
			}
		}
		row := map[string]any{
			"login":    string(login.Kind),
			"provider": providerSlugFor(login.Kind),
			"account":  account,
			"plan":     login.Plan,
			"valid":    login.Valid,
			"path":     login.Path,
			"routable": login.Kind == oauth.ClaudeCode || login.Kind == oauth.Codex,
		}
		if !login.Expires.IsZero() {
			row["expires"] = login.Expires.UTC().Format(time.RFC3339)
		}
		if name, ok := connected[string(login.Kind)]; ok {
			row["connected"] = true
			if name != "" {
				row["connected_account"] = name
			}
		}
		rows = append(rows, row)
	}
	writeJSON(w, map[string]any{"data": rows})
}

// providerSlugFor is the catalogue row a login belongs to, so the panel can file it without
// asking the gateway what its own providers are called.
func providerSlugFor(kind oauth.Kind) string {
	for slug, candidate := range subscriptionKinds {
		if candidate == kind {
			return slug
		}
	}
	for slug, candidate := range deviceSlugs {
		if candidate == kind {
			return slug
		}
	}
	if kind == oauth.Antigravity {
		return "antigravity"
	}
	return ""
}

// deviceSlugs are the catalogue rows whose sign-in this app drives itself, rather than
// borrowing from a CLI. Kept apart from subscriptionKinds because "import the login this
// machine already has" is meaningless for them — there is no CLI to read.
var deviceSlugs = map[string]oauth.Kind{
	"copilot":  oauth.Copilot,
	"xai":      oauth.Grok,
	"moonshot": oauth.Kimi,
	"meta":     oauth.Meta,
}

// sameAccount is "this live login is the one this connection was imported from". An empty
// address on either side means the pair cannot be told apart, and the live login wins: the
// alternative is refusing a connection that worked a moment ago.
func sameAccount(connection, live string) bool {
	if connection == "" || live == "" {
		return true
	}
	return strings.EqualFold(connection, live)
}

// existingSubscription is the connection this login already owns, if any.
//
// Matched on the CLI and the account address, because that pair is what a person sees: two
// Claude Max accounts are two connections, the same account twice is one. An account the
// provider would not name locally cannot be matched, and is appended rather than guessed at.
func existingSubscription(doc settings.Settings, login, account string) *settings.Provider {
	// A connection of this login that cannot answer is the one being replaced: its
	// credential is dead, which is exactly why somebody is signing in again. Matching on the
	// address alone missed it whenever the new credential named no address yet, and the same
	// login became a second row sitting beside the dead one.
	for i := range doc.Providers {
		candidate := &doc.Providers[i]
		if candidate.Login != login || !candidate.NeedsLogin {
			continue
		}
		if account == "" || strings.EqualFold(candidate.Account, account) {
			return candidate
		}
	}
	if account == "" {
		// No address on the new credential: Claude's Keychain item names a tier, not an
		// address, and the profile lookup that fills it can be the one call that failed. If
		// this login is connected exactly once, the new credential is that connection
		// refreshed, not a second account. Twice means somebody owns two, and a guess there
		// would overwrite the wrong one.
		var only *settings.Provider
		for i := range doc.Providers {
			if doc.Providers[i].Login != login {
				continue
			}
			if only != nil {
				return nil
			}
			only = &doc.Providers[i]
		}
		return only
	}
	for i := range doc.Providers {
		candidate := &doc.Providers[i]
		if candidate.Login == login && strings.EqualFold(candidate.Account, account) {
			return candidate
		}
	}
	return nil
}

// importSubscription is POST /v1/providers/oauth: use the login this machine already has.
//
// No browser, no paste, no client secret on a clipboard. If the CLI was never signed in,
// the answer says which command to run — that is the whole onboarding.
func (s *Server) importSubscription(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"` // catalogue slug: anthropic, openai, gemini
		Login    string `json:"login"`    // optional explicit CLI kind
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}

	slug := strings.ToLower(strings.TrimSpace(body.Provider))
	kind, ok := subscriptionKindFor(slug)
	if explicit := strings.TrimSpace(body.Login); explicit != "" {
		kind, ok = oauth.Kind(explicit), true
	}
	if !ok {
		http.Error(w, `{"error":{"message":"unknown subscription provider"}}`, http.StatusBadRequest)
		return
	}
	credential, err := readCLICredential(kind)
	s.writeImport(w, r.Context(), kind, body.Name, credential, err)
}

// writeImport stores the CLI's login as a connection, answering the panel's one import shape.
//
// It is one function because two routes end here: "use the login on this Mac" and "sign in,
// then use it". The panel should not care which happened.
func (s *Server) writeImport(w http.ResponseWriter, ctx context.Context, kind oauth.Kind, name string, credential oauth.Credential, err error) {
	if err == nil && credential.Access == "" {
		err = oauth.ErrNotFound
	}
	if err != nil {
		message := err.Error()
		if err == oauth.ErrNotFound {
			message = "No " + string(kind) + " login on this machine. Sign in with that CLI first."
		}
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"error": map[string]any{
			"message": message,
			"login":   string(kind),
		}})
		return
	}

	provider, err := s.storeLogin(ctx, kind, name, credential)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{
			"message": err.Error(),
		}})
		return
	}

	writeJSON(w, map[string]any{"data": map[string]any{
		"id":       provider.ID,
		"name":     provider.Name,
		"provider": provider.Kind,
		"account":  provider.Account,
		"login":    provider.Login,
		"expires":  provider.Expires,
		"auth":     "oauth",
	}})
}

// storeLogin is the one writer of a subscription connection.
//
// Two flows produce a credential — borrowing the one a CLI already holds, and a device
// sign-in the panel drives itself — and they must not drift: the same login imported twice
// has to be one connection no matter which route created it, and the credential has to be
// stored the same way for the refresh path to find it.
func (s *Server) storeLogin(ctx context.Context, kind oauth.Kind, name string, credential oauth.Credential) (settings.Provider, error) {
	slug := providerSlugFor(kind)
	if slug == "" {
		return settings.Provider{}, fmt.Errorf("no catalogue row for %q", kind)
	}

	// Whose plan this is. A Claude login names no address locally — its Keychain item holds
	// a token and a tier — so the one place that can answer is asked here, on the click,
	// where a short wait is expected. Every request would pay for it; an import does not.
	if credential.Account == "" {
		if address, aerr := oauth.AccountFor(ctx, credential); aerr == nil {
			credential.Account = address
		}
	}

	// The same login imported again is the same connection, not a second one. Clicking after
	// a re-login refreshes that connection's credential; appending instead left a twin that
	// spent the same plan and showed the same address twice.
	existing := existingSubscription(s.cfg.Store.Snapshot(), string(kind), credential.Account)

	provider := settings.Provider{
		ID:          settings.NewID(),
		Name:        strings.TrimSpace(name),
		Kind:        slug,
		BaseURL:     subscriptionBaseURL(kind),
		KeyID:       settings.NewID(),
		Auth:        "oauth",
		Login:       string(kind),
		Account:     credential.Account,
		Fingerprint: "",
	}
	if existing != nil {
		provider.ID = existing.ID
		provider.KeyID = existing.KeyID
		provider.Name = existing.Name
	}
	if provider.Name == "" {
		provider.Name = displayNameFor(slug)
	}
	if !credential.Expires.IsZero() {
		provider.Expires = credential.Expires.UTC().Format(time.RFC3339)
	}

	encoded, err := json.Marshal(credential)
	if err != nil {
		return settings.Provider{}, errors.New("could not store that login")
	}
	if err := s.writeSubscription(provider.KeyID, string(encoded)); err != nil {
		return settings.Provider{}, errors.New("could not store that login")
	}

	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == provider.ID {
				doc.Providers[i].Expires = provider.Expires
				doc.Providers[i].Account = provider.Account
				// A sign-in is the fix for "sign in again": the flag would otherwise outlive
				// the problem it describes, and the row would keep asking after it worked.
				doc.Providers[i].NeedsLogin = false
				return nil
			}
		}
		doc.Providers = append(doc.Providers, provider)
		if doc.ActiveProvider == "" {
			doc.ActiveProvider = provider.ID
		}
		return nil
	}); err != nil {
		return settings.Provider{}, errors.New("could not save the provider")
	}
	return provider, nil
}

// routable reports whether this login's wire is one the gateway can speak today.
//
// Claude Code's login talks to the ordinary Anthropic API, so it needs no translation at
// all. Codex's talks to the ChatGPT backend's Responses API, which is translated on the way
// out and back (codex.go). Gemini CLI's talks to Cloud Code Assist and needs its own pair;
// until that lands, its credential is imported and named but a card cannot route to it —
// saying so is better than a 404 that looks like a broken key.
func routable(provider settings.Provider) bool {
	if provider.Auth != "oauth" {
		return true
	}
	switch provider.Login {
	case string(oauth.ClaudeCode), string(oauth.Codex), string(oauth.Copilot), string(oauth.Grok),
		string(oauth.Kimi), string(oauth.Meta), string(oauth.Antigravity):
		return true
	}
	return false
}

// subscriptionBaseURL is where a subscription login may send requests.
//
// Not the API host: a subscription authenticates against the surface its own CLI uses, and
// an API-shaped host will reject a plan token outright.
func subscriptionBaseURL(kind oauth.Kind) string {
	switch kind {
	case oauth.ClaudeCode:
		return "https://api.anthropic.com"
	case oauth.Codex:
		return "https://chatgpt.com/backend-api/codex"
	case oauth.GeminiCLI:
		return "https://cloudcode-pa.googleapis.com"
	}
	return oauth.BaseURL(kind)
}

func displayNameFor(slug string) string {
	switch slug {
	case "anthropic":
		return "Claude Code"
	case "openai":
		return "Codex"
	case "gemini":
		return "Gemini CLI"
	case "copilot":
		return "GitHub Copilot"
	case "xai":
		return "Grok"
	case "moonshot":
		return "Kimi Code"
	case "meta":
		return "Meta Muse"
	case "antigravity":
		return "Antigravity"
	}
	return slug
}

// subscriptionModels is the catalogue for a login, which has no /v1/models to ask.
//
// An API-shaped list endpoint does not exist behind a plan token: the models are whatever
// the CLI is willing to call, and that is a fact about the client version, not something
// the endpoint will enumerate. Kept short and named the way the CLIs name them.
func subscriptionModels(slug string) []modelEntry {
	var ids []string
	switch strings.ToLower(slug) {
	// Two spellings for one plan: the catalogue key is `anthropic` (what the model list groups
	// by) and the login kind is `claude-code`. Matching only the first left a connected Claude
	// plan with no models at all, and the fallback below asks an API-shaped endpoint that a plan
	// token has nothing to answer with.
	case "anthropic", "claude", "claude-code":
		ids = []string{"claude-opus-4-5", "claude-sonnet-4-5", "claude-haiku-4-5"}
	case "openai", "openai-api":
		ids = []string{"gpt-5-codex", "gpt-5.1", "gpt-5.1-codex"}
	case "gemini", "google", "gemini-cli":
		ids = []string{"gemini-2.5-pro", "gemini-2.5-flash"}
	default:
		return nil
	}
	models := make([]modelEntry, 0, len(ids))
	for _, id := range ids {
		models = append(models, modelEntry{ID: id, Object: "model", OwnedBy: displayNameFor(slug)})
	}
	return models
}

// writeJSONStatus is writeJSON with a status, for the errors that are worth naming.
func writeJSONStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// subscriptionPricing is what a plan's model would have cost at list price.
//
// A plan does not bill per token, so its list endpoint carries no prices and every row read
// "included". Included is true and useless: it says nothing about what the same tokens would
// have cost, which is the question a person asks when deciding whether the plan is worth it.
// These are the vendor's published per-million prices, matched by family, and nothing else:
// a family this table has not heard of stays unpriced rather than being given a guess.
func subscriptionPricing(id string) *modelPricing {
	// One source, and no invented numbers. A price this gateway does not have is a price it
	// does not show: a family table here had haiku at 1/5 and the catalogue has it at 0.10/0.50,
	// so a guess in this position is a wrong number in a column people make decisions from.
	name := strings.ReplaceAll(strings.ToLower(id), ".", "-")
	if prices := openRouterPrices(); prices != nil {
		if price, ok := prices[name]; ok {
			return price
		}
	}
	return nil
}
