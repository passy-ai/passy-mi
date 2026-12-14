package gateway

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// memKeys stands in for the login Keychain. A real one cannot be used in a test: headless,
// a Keychain read for an item whose signature changed can block on a prompt that nobody is
// there to answer.
type memKeys struct {
	mu      sync.Mutex
	secrets map[string]string
}

func (m *memKeys) Get(account string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if secret, ok := m.secrets[account]; ok {
		return secret, nil
	}
	return "", errNoKey
}

func (m *memKeys) Set(account, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secrets[account] = secret
	return nil
}

func (m *memKeys) Delete(account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.secrets, account)
	return nil
}

// provider serves a fixed model list, and records the credential it was given so the test
// can prove the right key went to the right provider.
func provider(t *testing.T, wantKey string, models ...string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantKey {
			t.Errorf("provider got credential %q, want the key for itself", got)
		}
		data := make([]map[string]string, 0, len(models))
		for _, id := range models {
			data = append(data, map[string]string{"id": id, "object": "model"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
}

func newCatalogueServer(t *testing.T, providers []settings.Provider) *Server {
	t.Helper()
	return newCatalogueServerWithKeys(t, providers, &memKeys{})
}

func newCatalogueServerWithKeys(t *testing.T, providers []settings.Provider, keys *memKeys) *Server {
	t.Helper()
	store, err := settings.LoadAt(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	if err := store.Update(func(doc *settings.Settings) error {
		doc.Providers = providers
		doc.ServeModels = true
		return nil
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	logger := log.New(io.Discard, "", 0)
	return New(Config{Store: store, Keys: keys, Logger: logger})
}

// A card is a virtual key over several providers, so its catalogue is the union. The bug
// this pins: `/v1/models` was forwarded to whichever provider answered first, so a card
// covering three connections described itself as one of them.
func TestCardCatalogueIsTheUnionOfItsProviders(t *testing.T) {
	openai := provider(t, "key-openai", "gpt-5", "shared-model")
	defer openai.Close()
	anthropic := provider(t, "key-anthropic", "claude-x", "shared-model")
	defer anthropic.Close()

	keys := &memKeys{secrets: map[string]string{
		"k1": "key-openai",
		"k2": "key-anthropic",
	}}
	providers := []settings.Provider{
		{ID: "p1", Name: "OpenAI", Kind: "openai", BaseURL: openai.URL, KeyID: "k1"},
		{ID: "p2", Name: "Anthropic", Kind: "anthropic", BaseURL: anthropic.URL, KeyID: "k2"},
	}
	server := newCatalogueServerWithKeys(t, providers, keys)

	models, missing := server.collectModels(providers, catalogueDeadline)
	if len(missing) != 0 {
		t.Fatalf("missing providers: %v", missing)
	}
	ids := map[string]bool{}
	for _, model := range models {
		ids[model.ID] = true
	}
	for _, want := range []string{"gpt-5", "claude-x", "shared-model"} {
		if !ids[want] {
			t.Fatalf("catalogue is missing %q: %+v", want, models)
		}
	}
	if len(models) != 3 {
		t.Fatalf("a model served by two providers must be one row, got %d rows: %+v", len(models), models)
	}
	for _, model := range models {
		if model.ID == "shared-model" && len(model.Provider) != 2 {
			t.Fatalf("shared-model should name both providers, got %v", model.Provider)
		}
	}
}

// A connection whose key cannot be read, or whose provider is down, must not hide the
// models the other connections answered with.
func TestCatalogueSurvivesAProviderThatFails(t *testing.T) {
	live := provider(t, "key-live", "gpt-5")
	defer live.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"nope"}}`, http.StatusInternalServerError)
	}))
	defer dead.Close()

	providers := []settings.Provider{
		{ID: "p1", Name: "Live", Kind: "openai", BaseURL: live.URL, KeyID: "k1"},
		{ID: "p2", Name: "Broken", Kind: "openai", BaseURL: dead.URL, KeyID: "missing"},
	}
	keys := &memKeys{secrets: map[string]string{"k1": "key-live"}}
	server := newCatalogueServerWithKeys(t, providers, keys)

	models, missing := server.collectModels(providers, catalogueDeadline)
	if len(models) != 1 || models[0].ID != "gpt-5" {
		t.Fatalf("want the live provider's one model, got %+v", models)
	}
	// The name and the reason both: a connection that vanishes from the list without saying
	// why is the case this header exists for. `Broken` has no stored secret, so it fails
	// before any request is made.
	if len(missing) != 1 || missing[0].Name != "Broken" {
		t.Fatalf("want the broken provider reported as missing, got %v", missing)
	}
	if missing[0].Reason != "no-key" {
		t.Fatalf("want the reason a missing key, got %q", missing[0].Reason)
	}
}

// Scope: a card naming one provider sees that provider's models, not the fleet's.
func TestCardScopesTheCatalogue(t *testing.T) {
	a := provider(t, "key-a", "model-a")
	defer a.Close()
	b := provider(t, "key-b", "model-b")
	defer b.Close()

	cfg := settings.Settings{Providers: []settings.Provider{
		{ID: "pa", Name: "A", Kind: "openai", BaseURL: a.URL, KeyID: "ka"},
		{ID: "pb", Name: "B", Kind: "anthropic", BaseURL: b.URL, KeyID: "kb"},
	}}

	if got := len(providersFor(cfg, settings.Card{})); got != 2 {
		t.Fatalf("an unrestricted card sees every provider, got %d", got)
	}
	scoped := providersFor(cfg, settings.Card{Providers: []string{"pb"}})
	if len(scoped) != 1 || scoped[0].ID != "pb" {
		t.Fatalf("want only pb, got %+v", scoped)
	}
}

// Open means "asks without a key", not "any key will do": a mistyped card must not be
// handed a catalogue it cannot call from.
func TestCatalogueRefusesAPresentedBadKeyEvenWhenOpen(t *testing.T) {
	server := newCatalogueServer(t, nil)

	// Every header a caller may authenticate with, not just the one that was in mind.
	//
	// This test only tried `Authorization: Bearer`, and `credentialPresent` read two headers
	// while `authorized` read three: a wrong key sent as `X-Api-Key` was not recognised as an
	// attempt to authenticate, so an open list answered it with the whole catalogue instead of
	// a refusal. An agent whose key was simply wrong was then handed every model, which reads
	// as "my Claude-only key shows all models" and is a disclosure, not a display bug.
	for _, header := range []struct{ name, value string }{
		{"Authorization", "Bearer me_deadbeef"},
		{"X-Api-Key", "me_deadbeef"},
		{GatewayHeader, "me_deadbeef"},
		{LegacyGatewayHeader, "me_deadbeef"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set(header.name, header.value)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: want 401 for a presented bad key, got %d: %s",
				header.name, rec.Code, rec.Body.String())
		}
	}

	// A caller that sent nothing at all still gets the open list.
	open := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, open)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200 for no credential with an open list, got %d", rec.Code)
	}
}

// TestARefusalIsRefreshedOnEverySighting pins the bug that made this state flicker.
//
// The record used to be stamped once, when it was first made, so it aged out twenty minutes
// later and could never come back: every later refusal found the entry already there and
// left the old timestamp alone. The row said "expired", then read as connected for good.
func TestARefusalIsRefreshedOnEverySighting(t *testing.T) {
	c := &catalogueCache{}
	just := []settings.Provider{{Name: "OcGoDemo"}}
	refused := []missingProvider{{Name: "OcGoDemo", Reason: "401"}}

	c.noteRefusals(just, refused)
	if !c.refusedKey("OcGoDemo") {
		t.Fatal("a 401 from the vendor was not recorded as a refusal")
	}

	// Age it past the window without waiting twenty minutes.
	c.refused["OcGoDemo"] = time.Now().Add(-2 * refusalsTTL)
	if c.refusedKey("OcGoDemo") {
		t.Fatal("an old refusal was still trusted: the TTL is not applied")
	}

	// The vendor keeps refusing, which is a fresh sighting.
	c.noteRefusals(just, refused)
	if !c.refusedKey("OcGoDemo") {
		t.Fatal("a repeated refusal did not refresh the record, so it can never come back")
	}
}

// TestReplacingAKeyForgetsTheOldVerdict pins the other half: the answer is about the
// credential the vendor saw, so it stops being true when the credential changes.
func TestReplacingAKeyForgetsTheOldVerdict(t *testing.T) {
	c := &catalogueCache{}
	providers := []settings.Provider{{Name: "OcGoDemo"}}

	c.noteRefusals(providers, []missingProvider{{Name: "OcGoDemo", Reason: "401"}})
	c.forgetRefusal("OcGoDemo")
	if c.refusedKey("OcGoDemo") {
		t.Fatal("the refusal outlived the key it was about")
	}

	// A connection that answers again is also not refusing.
	c.noteRefusals(providers, nil)
	if c.refusedKey("OcGoDemo") {
		t.Fatal("a connection that answered a model list was still marked refused")
	}
}

// TestClaudeAndCodexAnswerToTheirFamily pins the prefixes agents type.
//
// The prefix was the label's slug, so a subscription imported as "Claude Code" answered to
// `claude-code/`. A person writing an agent config reaches for `claude/`, and a picker full
// of `claude-code/…` ids is not findable.
func TestClaudeAndCodexAnswerToTheirFamily(t *testing.T) {
	claude := settings.Provider{Name: "Claude Code", Kind: "anthropic", Login: "claude-code"}
	codex := settings.Provider{Name: "OpenAI", Kind: "openai", Login: "codex"}
	if got := prefixOf(claude); got != "claude" {
		t.Fatalf("Claude Code answers to %q, want claude", got)
	}
	if got := prefixOf(codex); got != "codex" {
		t.Fatalf("a Codex subscription answers to %q, want codex", got)
	}

	// A name a person chose is theirs, and the family must not overwrite it.
	named := settings.Provider{Name: "Work Seat", Kind: "anthropic", Nick: "work"}
	if got := prefixOf(named); got != "work" {
		t.Fatalf("a chosen handle was ignored: got %q, want work", got)
	}

	// A key-based connection has no family, so its label is still the answer.
	key := settings.Provider{Name: "CcDemo", Kind: "commandcode"}
	if got := prefixOf(key); got != "ccdemo" {
		t.Fatalf("a key connection answers to %q, want ccdemo", got)
	}
}

// TestTheOldPrefixStillRoutes pins that changing the spelling did not break the setups that
// already had the old one written down.
func TestTheOldPrefixStillRoutes(t *testing.T) {
	claude := settings.Provider{Name: "Claude Code", Kind: "anthropic", Login: "claude-code", Nick: "claude"}
	for _, spelling := range []string{"claude", "claude-code", "Claude-Code"} {
		if !answersTo(claude, spelling) {
			t.Fatalf("%q used to route to this connection and no longer does", spelling)
		}
	}
	if answersTo(claude, "codex") {
		t.Fatal("a Claude connection answered to codex")
	}
}

// A connection that declares modalities answers for the same model on a connection that does
// not. Command Code lists `deepseek/deepseek-v4.1-flash` with no modalities and OpenCode Go
// lists `deepseek-v4.1-flash` with an image in its input list: one model, two spellings, one
// answer, whichever key answered first.
func TestADeclaredModalityTravelsToTheSameModelOnAnotherConnection(t *testing.T) {
	models := applyModalities([]modelEntry{
		{ID: "deepseek/deepseek-v4.1-flash", OwnedBy: "CcDemo"},
		{ID: "deepseek-v4.1-flash", OwnedBy: "OcGoDemo", Modalities: &modelModalities{
			Input: []string{"text", "image/jpeg", "image/png"},
		}},
		{ID: "moonshotai/Kimi-K2.7-Code", OwnedBy: "CcDemo"},
	})
	for _, entry := range models {
		switch entry.ID {
		case "deepseek/deepseek-v4.1-flash", "deepseek-v4.1-flash":
			if got, want := strings.Join(entry.InputModalities, ","), "text,image"; got != want {
				t.Errorf("%s: input modalities %q, want %q", entry.ID, got, want)
			}
		case "moonshotai/Kimi-K2.7-Code":
			// Nothing declared it and no family claims it, so it stays unknown rather than
			// being called text-only: absent data is not a denial.
			if len(entry.InputModalities) != 0 {
				t.Errorf("undeclared model claimed %v", entry.InputModalities)
			}
		}
	}
}

// The word the caller reads is the kind, not the media type, and a declaration outranks a
// family match: a family list is a guess about a name.
func TestModalitiesAreNormalisedAndOutrankTheFamilyList(t *testing.T) {
	models := applyModalities([]modelEntry{
		{ID: "claude-haiku-5-5", Modalities: &modelModalities{Input: []string{"text"}}},
		{ID: "gpt-6-luna", Modalities: &modelModalities{Input: []string{"text", "application/pdf"}}},
	})
	for _, entry := range models {
		got := strings.Join(entry.InputModalities, ",")
		want := "text"
		if got != want {
			t.Errorf("%s: %q, want %q", entry.ID, got, want)
		}
		if entry.Modalities != nil {
			t.Errorf("%s: the vendor dialect leaked into the response", entry.ID)
		}
		if entry.Architecture == nil || strings.Join(entry.Architecture.InputModalities, ",") != want {
			t.Errorf("%s: architecture did not carry the same answer", entry.ID)
		}
	}
}

// The Go plan serves the Anthropic shape from its own base, and its catalogue says so. Sending
// a Messages request to the chat base is a 404 with no body, which reads as a model that does
// not exist.
func TestAGoPlanMessagesRequestGoesToTheAnthropicBase(t *testing.T) {
	chat := "https://opencode.ai/inference/go/openai/v1"
	cases := []struct{ incoming, want string }{
		{"/v1/messages", "https://opencode.ai/inference/go/anthropic/v1"},
		{"/v1/messages/count_tokens", "https://opencode.ai/inference/go/anthropic/v1"},
		{"/v1/chat/completions", chat},
		{"/v1/responses", chat},
	}
	for _, c := range cases {
		if got, want := openCodeBasePath(chat, c.incoming), c.want; got != want {
			t.Errorf("%s: %q, want %q", c.incoming, got, want)
		}
	}
}

// criterion: two connections made by hand are two connections. Every custom endpoint is
// stored with the vendor slug "byok", and the merge compared slugs, so whichever key answered
// first kept the model and the rest were dropped: `demo1/deepseek-v4.1-flash` reached a card
// while the Models page had no demo1 row at all, and its Provider menu never offered it.
func TestTwoConnectionsOfOneVendorBothNameTheModel(t *testing.T) {
	first := provider(t, "key-one", "deepseek-v4.1-flash", "only-here")
	defer first.Close()
	second := provider(t, "key-two", "deepseek-v4.1-flash", "only-there")
	defer second.Close()

	keys := &memKeys{secrets: map[string]string{"k1": "key-one", "k2": "key-two"}}
	providers := []settings.Provider{
		{ID: "p1", Name: "OcGoDemo", Kind: "byok", BaseURL: first.URL, KeyID: "k1", Nick: "ocgodemo"},
		{ID: "p2", Name: "demo1", Kind: "byok", BaseURL: second.URL, KeyID: "k2", Nick: "demo1"},
	}
	server := newCatalogueServerWithKeys(t, providers, keys)

	models, missing := server.collectModels(providers, catalogueDeadline)
	if len(missing) != 0 {
		t.Fatalf("missing providers: %v", missing)
	}
	refs := map[string]map[string]bool{}
	for _, model := range models {
		refs[model.ID] = map[string]bool{}
		for _, ref := range model.Provider {
			refs[model.ID][ref.Name] = true
		}
	}
	if len(refs["deepseek-v4.1-flash"]) != 2 {
		t.Fatalf("a model served by two connections must name both, got %v", refs["deepseek-v4.1-flash"])
	}
	if !refs["only-here"]["OcGoDemo"] || !refs["only-there"]["demo1"] {
		t.Fatalf("each connection keeps its own models: %v", refs)
	}
}

// criterion: a cleared handle means the vendor's own ids, and it survives the backfill that
// gives every other connection its family's prefix.
func TestAClearedHandleAddsNoPrefix(t *testing.T) {
	upstream := provider(t, "key-one", "deepseek-v4.1-flash")
	defer upstream.Close()

	providers := []settings.Provider{
		{ID: "p1", Name: "Passy", Kind: "byok", BaseURL: upstream.URL, KeyID: "k1", Nick: "passy"},
		{ID: "p2", Name: "demo1", Kind: "byok", BaseURL: upstream.URL, KeyID: "k2", Nick: "demo1"},
	}
	keys := &memKeys{secrets: map[string]string{"k1": "key-one", "k2": "key-one"}}
	server := newCatalogueServerWithKeys(t, providers, keys)

	// What the panel sends when the field is emptied.
	if put := renameForTest(t, server, "p2", `{"name":"demo1","nick":"","noPrefix":true}`); put.Code != http.StatusOK {
		t.Fatalf("clearing the handle answered %d: %s", put.Code, put.Body.String())
	}
	saved := server.cfg.Store.Snapshot()
	for _, item := range saved.Providers {
		if item.ID == "p2" && (!item.NoPrefix || item.Nick != "") {
			t.Fatalf("the cleared handle was stored as nick=%q noPrefix=%v", item.Nick, item.NoPrefix)
		}
	}

	// The startup backfill must leave it alone rather than putting the segment back.
	server.assignNicks()
	saved = server.cfg.Store.Snapshot()
	for _, item := range saved.Providers {
		if item.ID == "p2" && item.Nick != "" {
			t.Fatalf("the backfill restored the handle as %q", item.Nick)
		}
	}

	models, _ := server.collectModels(saved.Providers, catalogueDeadline)
	qualified := withQualifiedIDs(models)
	spellings := make([]string, 0, len(qualified))
	for _, model := range qualified {
		spellings = append(spellings, model.ID)
	}
	joined := strings.Join(spellings, " ")
	if strings.Contains(joined, "demo1/") {
		t.Fatalf("a cleared handle still qualifies its ids: %s", joined)
	}
	if !strings.Contains(joined, "passy/deepseek-v4.1-flash") {
		t.Fatalf("the connection with a handle lost its spelling: %s", joined)
	}
}

// renameForTest drives the rename route the way the panel does.
func renameForTest(t *testing.T, server *Server, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	key := server.cfg.Store.Snapshot().GatewayKey
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/v1/providers/"+id,
		strings.NewReader(body))
	request.Header.Set("X-Passy-Mi-Gateway-Key", key)
	request.Header.Set("Content-Type", "application/json")
	server.localMutation(recorder, request)
	return recorder
}

// criterion: a page never pays for a provider. The first read builds the list (there is
// nothing to draw otherwise); every read after that answers from what is held and starts a
// rebuild behind it, even when a connection takes seconds to answer.
func TestACatalogueReadDoesNotWaitForAProvider(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		if slow.Load() {
			time.Sleep(300 * time.Millisecond)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{
			{"id": "slow-model", "object": "model"},
		}})
	}))
	defer upstream.Close()

	providers := []settings.Provider{
		{ID: "p1", Name: "Slow", Kind: "byok", BaseURL: upstream.URL, KeyID: "k1", Nick: "slow"},
	}
	keys := &memKeys{secrets: map[string]string{"k1": "key-one"}}
	server := newCatalogueServerWithKeys(t, providers, keys)

	// The first read builds.
	recorder := httptest.NewRecorder()
	server.cataloguePanel(recorder, providers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("first read answered %d", recorder.Code)
	}

	// Stale, and the provider is still slow: the read must not wait for it.
	server.cat.reset()
	slow.Store(true)
	start := time.Now()
	recorder = httptest.NewRecorder()
	server.cataloguePanel(recorder, providers)
	took := time.Since(start)
	if took > 150*time.Millisecond {
		t.Fatalf("a read waited %s for the provider", took)
	}
	var body struct {
		Data []modelEntry `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(body.Data) == 0 {
		t.Fatal("a stale read answered with no models; it should draw what it has")
	}

	// And the rebuild behind it lands.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		server.cat.mu.Lock()
		running, at := server.cat.refreshing, server.cat.at
		server.cat.mu.Unlock()
		if !running && time.Since(at) < time.Second {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the rebuild never finished")
}

// criterion: a connection that is slow loses no rows. A rebuild that misses it keeps the
// models it last answered, and says so in the header, because a row that vanishes reads as a
// connection somebody deleted.
func TestASlowConnectionKeepsItsModels(t *testing.T) {
	var broken atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		if broken.Load() {
			http.Error(w, `{"error":{"message":"nope"}}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{
			{"id": "kept-model", "object": "model"},
		}})
	}))
	defer upstream.Close()

	providers := []settings.Provider{
		{ID: "p1", Name: "Flaky", Kind: "byok", BaseURL: upstream.URL, KeyID: "k1", Nick: "flaky"},
	}
	keys := &memKeys{secrets: map[string]string{"k1": "key-one"}}
	server := newCatalogueServerWithKeys(t, providers, keys)

	recorder := httptest.NewRecorder()
	server.cataloguePanel(recorder, providers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("first read answered %d", recorder.Code)
	}

	broken.Store(true)
	server.cat.reset()
	server.cataloguePanel(httptest.NewRecorder(), providers)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		server.cat.mu.Lock()
		running := server.cat.refreshing
		server.cat.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	recorder = httptest.NewRecorder()
	server.cataloguePanel(recorder, providers)
	var body struct {
		Data []modelEntry `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	var found bool
	for _, model := range body.Data {
		if model.ID == "kept-model" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the failed connection's models left the list: %+v", body.Data)
	}
	if header := recorder.Header().Get(MissingHeader); !strings.Contains(header, "Flaky") {
		t.Errorf("the header does not name the failed connection: %q", header)
	}
}
