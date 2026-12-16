package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// A card is a virtual key: one credential that stands for several providers. Its model list
// has to say the same thing. Forwarding `/v1/models` to whichever provider happened to be
// first answered with that provider's list — so a card covering OpenAI, Anthropic and a
// local server showed one of them, and looked like the gateway knew only one.
//
// So the catalogue is assembled: every provider the caller may reach is asked, the answers
// are merged by model id, and each model remembers who serves it. Merged rather than
// concatenated, because the same id at two providers is one model the caller can ask for.

const (
	catalogueTimeout = 25 * time.Second
	// A model list changes when someone adds a key, not between two requests. Ten seconds
	// keeps an agent's discovery call off the providers' rate limits without making the
	// panel wait on a stale cache after a key is added.
	catalogueTTL = 10 * time.Second
	// The deadline for the whole fan-out, not just for one provider's HTTP call: a
	// subscription's catalogue is reached through a credential and a token refresh, and a
	// refresh that waits on a slow identity service held the agent's discovery call open far
	// past the per-provider timeout. Whatever has not answered by now is named as missing,
	// which is the same thing the caller already sees for a provider that refused.
	catalogueDeadline = 8 * time.Second
	// catalogueRebuildBudget is the patience of a rebuild nobody is waiting for. Passy answers
	// its model list in 3.78s on a good minute and longer on a cold one, and cutting it off at
	// the inline deadline is how three working connections came back as "no answer".
	catalogueRebuildBudget = 45 * time.Second
)

var errNoKey = errors.New("no key for this provider")

// errSlowCatalogue names a provider that did not answer inside the deadline. It is reported
// exactly like a refusal: in the `missing` header, never in the body.
var errSlowCatalogue = errors.New("no answer before the catalogue deadline")

// statusError is a provider's own answer, kept so the log can say what it said without
// anyone having to read a stack.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string {
	if e.body == "" {
		return fmt.Sprintf("provider answered %d", e.code)
	}
	return fmt.Sprintf("provider answered %d: %s", e.code, e.body)
}

// providerRef is how a model names a connection. Objects rather than bare strings because
// the panel's decoder expects objects, and a list it cannot decode is an empty Models page.
type providerRef struct {
	ProviderID string `json:"provider_id"`
	// ConnID is the connection itself. ProviderID is the vendor slug, and every connection
	// made by hand shares the slug "byok": merging by it meant the second one's models were
	// silently dropped, so `demo1/deepseek-v4.1-flash` reached a card while the Models page
	// had no demo1 row at all.
	ConnID string `json:"connection_id,omitempty"`
	// NoPrefix means this connection answers to no handle, so its models keep the ids the
	// vendor gave them.
	NoPrefix bool   `json:"no_prefix,omitempty"`
	Name     string `json:"name,omitempty"`
	// Prefix is the segment this connection's models are addressable under, when it differs
	// from the slug of Name. Carried on the ref so the qualified ids, the route that serves
	// them and the header naming the seat all read one answer instead of three spellings of
	// the same connection.
	Prefix string `json:"prefix,omitempty"`
}

type modelEntry struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	// Enabled answers the panel only: false is a model a person switched off. The agent list
	// never carries it, because a model switched off is not in that answer at all.
	Enabled  *bool         `json:"enabled,omitempty"`
	OwnedBy  string        `json:"owned_by,omitempty"`
	Provider []providerRef `json:"providers,omitempty"`
	// InputModalities is what the model accepts. A client that advertises "text" alone
	// refuses to attach an image, and until the list said otherwise every model here looked
	// text-only, so a screenshot in an agent became a 400 before it left the machine.
	// Omitted when unknown rather than guessed at.
	//
	// Two spellings for the same fact: the OpenAI-compatible list (and this panel, and
	// Manifest) reads input_modalities, while the harness plugin reads inputModalities
	// straight off the response. One of them going without would be a vision model that
	// half the clients still call blind.
	InputModalities   []string `json:"input_modalities,omitempty"`
	InputModalitiesC  []string `json:"inputModalities,omitempty"`
	OutputModalities  []string `json:"output_modalities,omitempty"`
	OutputModalitiesC []string `json:"outputModalities,omitempty"`

	// Modalities is the second dialect of the same fact, and the one OpenCode Go speaks:
	// input and output lists that mix a bare kind ("text") with media types ("image/png").
	// Read into the fields above and then dropped, because a caller comparing against the
	// words it knows reads "image", not "image/png".
	Modalities *modelModalities `json:"modalities,omitempty"`
	// Capabilities is the third spelling, where the same catalogues also put tools and
	// reasoning. Read for its modalities, then dropped: echoing a nested vendor object back
	// to a caller that reads none of it is noise on the wire.
	Capabilities *modelCapabilities `json:"capabilities,omitempty"`
	// CanonicalID is the catalogue's own name for the model, which is how the same weights
	// are recognised across two connections that spell the id differently.
	CanonicalID string `json:"canonical_id,omitempty"`

	// What the provider itself said about the model, carried through rather than invented.
	// Every one of these vendors exposes the same facts in nearly the same shape (OpenRouter
	// sends `pricing` per token and `context_length`, OpenAI sends `context_window`), so a
	// route can be priced from its own answer. This is why the panel no longer needs a
	// compiled price table: a new model is priced because its provider said so.
	Pricing       *modelPricing      `json:"pricing,omitempty"`
	ContextLength int                `json:"context_length,omitempty"`
	ContextWindow int                `json:"context_window,omitempty"`
	Architecture  *modelArchitecture `json:"architecture,omitempty"`
}

// modelPricing is USD, in the two spellings providers use: `prompt`/`completion` per token
// (OpenRouter) and `input`/`output` per million tokens (the OpenAI-shaped catalogues).
type modelPricing struct {
	Prompt     string `json:"prompt,omitempty"`
	Completion string `json:"completion,omitempty"`
	Input      string `json:"input,omitempty"`
	Output     string `json:"output,omitempty"`
	// Cache rates use the names OpenRouter publishes. The `input_cache_*` fields arrive
	// per token; the plain cache fields hold normalised per-million rates. Both are read
	// through priceOf, so a catalogue can spell either unit and land on the same number.
	CacheRead         string `json:"cache_read,omitempty"`
	CacheWrite        string `json:"cache_write,omitempty"`
	CacheWrite1h      string `json:"cache_write_1h,omitempty"`
	InputCacheRead    string `json:"input_cache_read,omitempty"`
	InputCacheWrite   string `json:"input_cache_write,omitempty"`
	InputCacheWrite1h string `json:"input_cache_write_1h,omitempty"`
}

type modelArchitecture struct {
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
}

// modelModalities and modelCapabilities are how the richer catalogues spell what a model
// accepts. They exist to be read, not to be sent back: the normalised answer travels in
// input_modalities.
type modelModalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

type modelCapabilities struct {
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	Vision           *bool    `json:"vision,omitempty"`
}

// missingProvider is a connection that answered the catalogue with nothing, and the short
// reason it gave.
//
// Being absent from the list is not the same as having no models, and a caller cannot tell
// the two apart from an OpenAI-shaped body: a connection whose key the vendor refused simply
// disappears, which is how a whole plan went missing from `/v1/models` while the app said
// nothing at all. The reason is a status code or a word, never a response body, because this
// travels in a header.
type missingProvider struct {
	Name   string
	Reason string
}

func (m missingProvider) String() string {
	if m.Reason == "" {
		return m.Name
	}
	return m.Name + "=" + m.Reason
}

type catalogueCache struct {
	mu      sync.Mutex
	key     string
	at      time.Time
	models  []modelEntry
	missing []missingProvider
	// refused is per connection and outlives the slot above: the vendor's word about one
	// credential is not a property of whichever scope was asked for last.
	refused map[string]time.Time
	// refreshing is set while a background rebuild runs, so a page that opens twice in one
	// second starts one rebuild rather than two.
	refreshing bool
	// carried is when each connection last failed a rebuild. Its models stay on the list
	// while the failure is recent: a row that disappears because a vendor was slow reads as
	// a connection that was deleted.
	carried map[string]time.Time
	// said is the last failure written to the log for each connection. An endpoint that is
	// down is asked again on every catalogue refresh, and the log filled with the same
	// sentence every twenty seconds: the failure is news once, then it is a state.
	said map[string]logged
	// The routing index, kept longer than the list itself. A model list is for a person to
	// read and is allowed to be ten seconds old; which connection serves a model is what a
	// request is routed by, and rebuilding that every ten seconds would spend a provider
	// call per chat. Separate timestamps, one build.
	kinds    map[string]map[string]bool
	kindsKey string
	kindsAt  time.Time
	// building serialises the rebuild, so two requests arriving on a cold cache ask the
	// providers once rather than once each.
	building sync.Mutex
}

// refusalsTTL is how long a vendor's refusal is trusted before the row stops claiming it.
//
// The record is cleared the moment the connection answers a model list again, which is what
// happens seconds after a replacement key is pasted, so this only matters for a connection
// nobody asks about: a refusal from an hour ago is a fact about an hour ago.
const refusalsTTL = 20 * time.Minute

// noteRefusals records which connections the vendor refused, and forgets the ones that
// answered.
//
// Kept here rather than read out of the cache slot, because the slot holds one scope at a
// time: it is whatever the last caller asked for, so a refusal recorded while the panel was
// listing everything disappeared the moment an agent asked `/v1/models` with one card, and
// the dead connection went back to reading as healthy. The page flickered with it.
func (c *catalogueCache) noteRefusals(providers []settings.Provider, missing []missingProvider) {
	reasons := make(map[string]string, len(missing))
	for _, item := range missing {
		reasons[item.Name] = item.Reason
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused == nil {
		c.refused = map[string]time.Time{}
	}
	now := time.Now()
	for _, provider := range providers {
		reason, failed := reasons[provider.Name]
		switch {
		case failed && (reason == "401" || reason == "403"):
			// Stamped on every observation, not only the first. Stamping once meant the
			// record aged out twenty minutes after it was made and could never come back,
			// because the next refusal found the entry already present and left the old
			// timestamp in place: the row said "expired", then went back to "connected" for
			// good while the vendor kept refusing.
			c.refused[provider.Name] = now
		case !failed:
			// It answered, so whatever it said before is spent.
			delete(c.refused, provider.Name)
		}
	}
}

type logged struct {
	message string
	at      time.Time
}

// failureIsNews reports whether this failure is worth a line in the log.
//
// The first failure for a connection is, and so is a different one: an endpoint that goes from
// refusing the key to refusing the request is a second fact. The same sentence again within
// the window is not.
func (c *catalogueCache) failureIsNews(name string, err error) bool {
	message := err.Error()
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.said == nil {
		c.said = map[string]logged{}
	}
	if last, held := c.said[name]; held && last.message == message && now.Sub(last.at) < failureTTL {
		return false
	}
	c.said[name] = logged{message: message, at: now}
	return true
}

// failureTTL is how long one connection's identical failure stays quiet. Long enough to keep a
// dead endpoint from writing its whole reason every refresh, short enough that a day-old
// message is not presented as current.
const failureTTL = 10 * time.Minute

// forgetRefusal drops what the catalogue last said about one connection.
//
// Called when the connection's secret changes under it: the vendor has not seen the new
// credential yet, so the old answer is not a fact about the new one.
// reset drops the cached list, for a change that makes every entry in it out of date: an
// address edited, a connection removed. The refusals stay, because they are about
// credentials rather than about what was listed.
func (c *catalogueCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Stale, not empty: the next read still has a list to draw while the rebuild runs.
	c.at = time.Time{}
	c.kindsAt = time.Time{}
}

func (c *catalogueCache) forgetRefusal(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.refused, name)
}

// refusedKey reports whether this connection's credential was refused by the vendor.
//
// `key_state` used to mean only "a secret is stored", which is true of a key that expired
// months ago. That made a dead connection look healthy on the page where a person goes to
// find out why it is dead, and the only trace was an empty model list on a different page.
// The catalogue already learns the answer, because asking for the list is the first thing
// that needs the key.
func (c *catalogueCache) refusedKey(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, held := c.refused[name]
	return held && time.Since(at) < refusalsTTL
}

// kindsTTL is how long "who serves this model" is trusted. Long enough that a session of
// requests pays for the catalogue once, short enough that a plan gaining a model is picked
// up without a relaunch.
const kindsTTL = 10 * time.Minute

// kindIndex turns a catalogue into model id → the vendor kinds that list it.
func kindIndex(models []modelEntry) map[string]map[string]bool {
	index := make(map[string]map[string]bool, len(models))
	for _, entry := range models {
		set := index[entry.ID]
		if set == nil {
			set = map[string]bool{}
			index[entry.ID] = set
		}
		for _, ref := range entry.Provider {
			if ref.ProviderID != "" {
				set[ref.ProviderID] = true
			}
		}
	}
	return index
}

// catalogue answers GET /v1/models for the providers in scope.
//
// `providers` is already the set the caller may use: a card's list, or every connection
// when the list is open.
func (s *Server) catalogue(w http.ResponseWriter, providers []settings.Provider) {
	s.catalogued(w, providers, false)
}

// cataloguePanel is the same list for the panel, with the switched-off models kept and
// marked, because a page whose row disappears when it is switched off cannot switch it back.
func (s *Server) cataloguePanel(w http.ResponseWriter, providers []settings.Provider) {
	s.catalogued(w, providers, true)
}

func (s *Server) catalogued(w http.ResponseWriter, providers []settings.Provider, panel bool) {
	if len(providers) == 0 {
		writeJSON(w, map[string]any{"data": []modelEntry{}})
		return
	}

	scope := make([]string, 0, len(providers))
	for _, provider := range providers {
		scope = append(scope, provider.ID)
	}
	sort.Strings(scope)
	cacheKey := strings.Join(scope, ",")

	// The cache holds what the providers answered; this filter holds what the person chose.
	// Applied on every read so a switch takes effect on the next request instead of on the
	// next catalogue refresh.
	cfg := s.cfg.Store.Snapshot()

	// A read answers from what is here and starts a rebuild if what is here is old. The
	// rebuild used to happen inside the request, so the first page opened after ten quiet
	// seconds paid for every provider: Passy alone takes 3.78s, and the fan-out is capped at
	// 8s, which is what a person felt as "the models page took a while".
	s.cat.mu.Lock()
	held := s.cat.models != nil
	models, missing := s.cat.models, s.cat.missing
	stale := s.cat.key != cacheKey || time.Since(s.cat.at) >= catalogueTTL
	s.cat.mu.Unlock()

	if held {
		if stale {
			s.rebuildCatalogue(providers, cacheKey)
		}
		writeCatalogue(w, switchVisibility(models, cfg, panel), missing, panel)
		return
	}

	// Nothing cached at all: this one has to build, because a caller with no list has nothing
	// to be shown. It happens once per launch, not once per read.
	models, missing = s.collectModels(providers, catalogueDeadline)
	s.cat.noteRefusals(providers, missing)

	s.cat.mu.Lock()
	s.cat.key, s.cat.at, s.cat.models, s.cat.missing = cacheKey, time.Now(), models, missing
	s.cat.kindsKey, s.cat.kindsAt, s.cat.kinds = cacheKey, time.Now(), kindIndex(models)
	s.cat.mu.Unlock()

	writeCatalogue(w, switchVisibility(models, cfg, panel), missing, panel)
}

// rebuildCatalogue refreshes the list off the request path.
//
// One at a time: two pages opening a second apart are one reason to ask, not two. What the
// rebuild cannot do is lose a connection that is merely slow. Entries belonging to a failed
// connection stay on the list for catalogueKeep, and the failure is reported in the header
// beside them, because a row that vanishes reads as a deletion.
func (s *Server) rebuildCatalogue(providers []settings.Provider, cacheKey string) {
	s.cat.mu.Lock()
	if s.cat.refreshing {
		s.cat.mu.Unlock()
		return
	}
	s.cat.refreshing = true
	previous := s.cat.models
	carried := s.cat.carried
	s.cat.mu.Unlock()

	go func() {
		models, missing := s.collectModels(providers, catalogueRebuildBudget)
		s.cat.noteRefusals(providers, missing)

		models, carried = carryForward(models, previous, missing, carried)

		s.cat.mu.Lock()
		// A rebuild that answered nothing at all does not replace a list that answered: the
		// providers were slow, and the last list is still the best evidence there is.
		if len(models) > 0 || len(s.cat.models) == 0 {
			s.cat.key, s.cat.at, s.cat.models, s.cat.missing = cacheKey, time.Now(), models, missing
			s.cat.kindsKey, s.cat.kindsAt, s.cat.kinds = cacheKey, time.Now(), kindIndex(models)
		}
		s.cat.carried = carried
		s.cat.refreshing = false
		s.cat.mu.Unlock()
	}()
}

// catalogueKeep is how long a connection's models may stand in for a rebuild it failed.
const catalogueKeep = 10 * time.Minute

// carryForward keeps the models of a connection that did not answer this time.
//
// The alternative was a list that loses rows whenever a vendor is slow, which reads as
// connections disappearing from the page. Anything carried longer than catalogueKeep is
// dropped, so a connection that is really gone does leave.
func carryForward(
	fresh, previous []modelEntry, failed []missingProvider, carried map[string]time.Time,
) ([]modelEntry, map[string]time.Time) {
	if carried == nil {
		carried = map[string]time.Time{}
	}
	gone := map[string]bool{}
	for _, item := range failed {
		carried[item.Name] = time.Now()
	}
	for name, at := range carried {
		answering := true
		for _, item := range failed {
			if item.Name == name {
				answering = false
				break
			}
		}
		if answering {
			// It answered, so there is nothing to stand in for any more.
			delete(carried, name)
			continue
		}
		if time.Since(at) > catalogueKeep {
			delete(carried, name)
			gone[name] = true
		}
	}

	seen := make(map[string]bool, len(fresh))
	for _, model := range fresh {
		seen[model.ID] = true
	}
	out := fresh
	for _, model := range previous {
		if seen[model.ID] {
			continue
		}
		keep := false
		for _, ref := range model.Provider {
			if _, stale := carried[ref.Name]; stale && !gone[ref.Name] {
				keep = true
				break
			}
		}
		if keep {
			out = append(out, model)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, carried
}

// switchVisibility answers one of two questions from the same switch lists. An agent asks
// what it may call, so a model switched off is not in the answer. The panel asks what it may
// switch on, so the model is there and says it is off.
func switchVisibility(models []modelEntry, cfg settings.Settings, panel bool) []modelEntry {
	if !panel {
		return filterDisabled(models, cfg)
	}
	if len(cfg.DisabledModels) == 0 && len(cfg.DisabledModelProviders) == 0 {
		return models
	}
	offModel := make(map[string]bool, len(cfg.DisabledModels))
	for _, id := range cfg.DisabledModels {
		offModel[id] = true
	}
	offKind := make(map[string]bool, len(cfg.DisabledModelProviders))
	for _, kind := range cfg.DisabledModelProviders {
		offKind[kind] = true
	}
	out := make([]modelEntry, 0, len(models))
	for _, model := range models {
		enabled := !offModel[model.ID]
		if enabled && len(model.Provider) > 0 {
			enabled = false
			for _, ref := range model.Provider {
				if !offKind[ref.ProviderID] {
					enabled = true
					break
				}
			}
		}
		model.Enabled = &enabled
		out = append(out, model)
	}
	return out
}

// filterDisabled drops the models a person switched off, and the models whose only providers
// are switched off. A model two providers serve survives its own provider being switched off,
// because the caller can still reach it — hiding it would be a lie about what this gateway
// can answer.
func filterDisabled(models []modelEntry, cfg settings.Settings) []modelEntry {
	if len(cfg.DisabledModels) == 0 && len(cfg.DisabledModelProviders) == 0 {
		return models
	}
	offModel := make(map[string]bool, len(cfg.DisabledModels))
	for _, id := range cfg.DisabledModels {
		offModel[id] = true
	}
	offKind := make(map[string]bool, len(cfg.DisabledModelProviders))
	for _, kind := range cfg.DisabledModelProviders {
		offKind[kind] = true
	}
	kept := make([]modelEntry, 0, len(models))
	for _, model := range models {
		if offModel[model.ID] {
			continue
		}
		if len(model.Provider) == 0 {
			kept = append(kept, model)
			continue
		}
		for _, ref := range model.Provider {
			if !offKind[ref.ProviderID] {
				kept = append(kept, model)
				break
			}
		}
	}
	return kept
}

// collectModels asks every provider in scope, in parallel, and merges the answers.
//
// A provider that fails is named in `missing` and skipped: one dead connection must not
// hide the models of the others, and one unreadable key must not empty the catalogue.
func (s *Server) collectModels(providers []settings.Provider, budget time.Duration) ([]modelEntry, []missingProvider) {
	if len(providers) == 0 {
		return []modelEntry{}, nil
	}

	type result struct {
		id       string
		name     string
		kind     string
		login    string
		nick     string
		noPrefix bool
		models   []modelEntry
		err      error
	}
	// Each provider answers into a channel rather than into a shared slice: the slow ones
	// are still running when this function returns, and a write into a slot someone else is
	// reading is the kind of race a deadline in front of a fan-out always introduces.
	answered := make(chan struct {
		index int
		row   result
	}, len(providers))
	for i, provider := range providers {
		go func(i int, provider settings.Provider) {
			models, err := s.fetchModels(provider)
			answered <- struct {
				index int
				row   result
			}{i, result{
				id:       provider.ID,
				name:     provider.Name,
				kind:     provider.Kind,
				login:    provider.Login,
				nick:     provider.Nick,
				noPrefix: provider.NoPrefix,
				models:   models,
				err:      err,
			}}
		}(i, provider)
	}

	results := make([]result, len(providers))
	filled := make([]bool, len(providers))
	deadline := time.After(budget)
	for pending := len(providers); pending > 0; pending-- {
		select {
		case got := <-answered:
			results[got.index] = got.row
			filled[got.index] = true
		case <-deadline:
			s.log.Printf("catalogue: deadline after %s, answering with what arrived", budget)
			for i := range results {
				if !filled[i] {
					results[i] = result{
						id:       providers[i].ID,
						name:     providers[i].Name,
						kind:     providers[i].Kind,
						login:    providers[i].Login,
						nick:     providers[i].Nick,
						noPrefix: providers[i].NoPrefix,
						err:      errSlowCatalogue,
					}
				}
			}
			pending = 0
		}
	}

	merged := map[string]*modelEntry{}
	order := make([]string, 0, 64)
	missing := make([]missingProvider, 0)
	for _, result := range results {
		if result.err != nil {
			missing = append(missing, missingProvider{Name: result.name, Reason: catalogueReason(result.err)})
			if s.cat.failureIsNews(result.name, result.err) {
				s.log.Printf("catalogue: provider=%s err=%v", result.name, result.err)
			}
			continue
		}
		for _, model := range result.models {
			if model.ID == "" {
				continue
			}
			if notAChatModel(result.kind, model.ID) {
				continue
			}
			ref := providerRef{
				ProviderID: result.kind,
				ConnID:     result.id,
				NoPrefix:   result.noPrefix,
				Name:       result.name,
				Prefix:     cataloguePrefix(result.nick, result.login, result.kind, result.name),
			}
			if result.noPrefix {
				ref.Prefix = ""
			}
			// Read the connection's own dialect before merging, so a declaration survives the
			// duplicate: OpenCode Go answers with modalities for models Command Code also
			// serves, and the row must not lose them because another key answered first.
			declared := declareModalities(model)
			if existing, ok := merged[model.ID]; ok {
				// The same model at two providers: one row, both names. This is the case a
				// card exists for — the caller does not care which key answers.
				if !hasConnection(existing.Provider, ref.ConnID, ref.ProviderID) {
					existing.Provider = append(existing.Provider, ref)
				}
				if len(existing.InputModalities) == 0 && len(declared.InputModalities) > 0 {
					existing.InputModalities = declared.InputModalities
					existing.InputModalitiesC = declared.InputModalities
				}
				if len(existing.OutputModalities) == 0 && len(declared.OutputModalities) > 0 {
					existing.OutputModalities = declared.OutputModalities
					existing.OutputModalitiesC = declared.OutputModalities
				}
				continue
			}
			entry := declared
			entry.Object = "model"
			if entry.OwnedBy == "" {
				entry.OwnedBy = result.name
			}
			entry.Provider = []providerRef{ref}
			merged[model.ID] = &entry
			order = append(order, model.ID)
		}
	}

	models := make([]modelEntry, 0, len(order))
	for _, id := range order {
		models = append(models, *merged[id])
	}
	models = applyModalities(models)
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, missing
}

// catalogueReason turns a fetch failure into one word for a header.
//
// A status code is the useful part of "provider answered 401: {\"error\":...}": it already
// says whether the key was refused, the page was not found, or the vendor is unwell, and it
// cannot carry a credential or a body into a response header.
func catalogueReason(err error) string {
	var status *statusError
	if errors.As(err, &status) {
		return strconv.Itoa(status.code)
	}
	switch {
	case errors.Is(err, errSlowCatalogue):
		return "timeout"
	case errors.Is(err, errNoKey):
		return "no-key"
	}
	return "error"
}

// writeCatalogue names the providers that did not answer in a header rather than in the
// body: the body is an OpenAI-shaped list and a caller parsing it should not have to know
// about this gateway's opinions. The header is for whoever is debugging.
// visionFamilies are the model families that ship image input, matched the same way the
// harnesses match them: by name. A model that is not in the list is left undeclared, because
// claiming sight for a text model produces a failed request instead of a clear refusal.
var visionFamilies = []string{
	"claude-", "gpt-4o", "gpt-4.1", "gpt-5", "gpt-6", "o3", "o4",
	"gemini", "grok-2", "grok-3", "grok-4", "qwen-vl", "qwen2-vl", "qwen3-vl",
	"llava", "pixtral", "glm-4v", "internvl", "cogvlm", "omni", "kimi-k2-vl",
	"minimax-vl", "step-1v", "vision", "llama-3.2-vision", "deepseek-vl",
}

// notAChatModel drops the ids a vendor publishes that are not models an agent can call.
// Antigravity lists its editor's inline-completion models beside its chat models, so
// `tab_flash_lite_preview` appeared in the panel as a model you could route to and could not:
// a list is only useful if everything in it answers.
func notAChatModel(kind, id string) bool {
	lowered := strings.ToLower(id)
	if kind == "antigravity" {
		return strings.HasPrefix(lowered, "tab_") || strings.HasPrefix(lowered, "tab-")
	}
	return false
}

// applyModalities says what each model accepts, from the best answer available: what its own
// connection declared, then what any other connection declared about the same model, then its
// family name as a last resort.
//
// Three sources in that order, because they are three kinds of evidence. A connection
// answering about an id it serves is a fact. The same model declared by another connection is
// the same fact about the same weights, and it is the one that was missing: OpenCode Go names
// the modalities of thirty models and Command Code lists the same families with no modalities
// at all, so the list a harness reads depended on which key answered. A family match is a
// guess about a name, and guessing is the last word rather than the first.
func applyModalities(models []modelEntry) []modelEntry {
	for i := range models {
		models[i] = declareModalities(models[i])
	}
	// What every connection declared, under every spelling of the model it declared it about.
	declared := make(map[string][]string, len(models))
	for _, entry := range models {
		if len(entry.InputModalities) == 0 {
			continue
		}
		for _, key := range modelKeys(entry) {
			if _, seen := declared[key]; !seen {
				declared[key] = entry.InputModalities
			}
		}
	}
	for i := range models {
		entry := &models[i]
		if len(entry.InputModalities) == 0 {
			for _, key := range modelKeys(*entry) {
				if found, ok := declared[key]; ok {
					entry.InputModalities = found
					entry.InputModalitiesC = found
					break
				}
			}
		}
		if len(entry.InputModalities) == 0 && familyTakesImages(entry.ID) {
			entry.InputModalities = []string{"text", "image"}
			entry.InputModalitiesC = entry.InputModalities
		}
		if len(entry.InputModalities) == 0 {
			continue
		}
		// OpenRouter's shape, which is where the other half of the clients look for this.
		if entry.Architecture == nil {
			entry.Architecture = &modelArchitecture{}
		}
		entry.Architecture.InputModalities = entry.InputModalities
		if len(entry.Architecture.OutputModalities) == 0 {
			entry.Architecture.OutputModalities = entry.OutputModalities
		}
	}
	return models
}

// declareModalities reads every dialect a connection can answer in into the two standard
// spellings, and drops the vendor's own nesting afterwards.
func declareModalities(entry modelEntry) modelEntry {
	if entry.ContextLength == 0 && entry.ContextWindow > 0 {
		entry.ContextLength = entry.ContextWindow
	}
	declared := entry.InputModalities
	if len(declared) == 0 {
		declared = entry.InputModalitiesC
	}
	output := entry.OutputModalities
	if len(output) == 0 {
		output = entry.OutputModalitiesC
	}
	if entry.Architecture != nil {
		if len(declared) == 0 {
			declared = entry.Architecture.InputModalities
		}
		if len(output) == 0 {
			output = entry.Architecture.OutputModalities
		}
	}
	if entry.Capabilities != nil {
		if len(declared) == 0 {
			declared = entry.Capabilities.InputModalities
		}
		if len(output) == 0 {
			output = entry.Capabilities.OutputModalities
		}
	}
	if entry.Modalities != nil {
		if len(declared) == 0 {
			declared = entry.Modalities.Input
		}
		if len(output) == 0 {
			output = entry.Modalities.Output
		}
	}
	entry.InputModalities = normaliseModalities(declared)
	entry.InputModalitiesC = entry.InputModalities
	entry.OutputModalities = normaliseModalities(output)
	entry.OutputModalitiesC = entry.OutputModalities
	entry.Modalities = nil
	entry.Capabilities = nil
	return entry
}

// normaliseModalities reduces a vendor's spelling to the kinds an agent can declare: a media
// type is its kind, so "image/png" is "image", and a kind nothing here asks about is dropped
// rather than passed on. A caller compares these against words it knows, and one it does not
// recognise is a model it cannot attach an image to.
func normaliseModalities(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		kind := strings.ToLower(strings.TrimSpace(value))
		if i := strings.IndexByte(kind, '/'); i > 0 {
			kind = kind[:i]
		}
		if kind != "text" && kind != "image" {
			continue
		}
		if seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, kind)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// modelKeys are the spellings one model is addressable by across connections. Command Code
// lists `deepseek/deepseek-v4.1-flash` where OpenCode Go lists `deepseek-v4.1-flash`, and the
// catalogue also carries a `canonical_id`; a declaration under any of them is a fact about the
// model, not about the connection that happened to say it.
func modelKeys(entry modelEntry) []string {
	keys := make([]string, 0, 3)
	add := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" {
			return
		}
		keys = append(keys, id)
		if i := strings.LastIndexByte(id, '/'); i >= 0 && i+1 < len(id) {
			keys = append(keys, id[i+1:])
		}
	}
	add(entry.ID)
	add(entry.CanonicalID)
	return keys
}

// familyTakesImages is the last resort: the families that ship image input, matched by name.
func familyTakesImages(id string) bool {
	id = strings.ToLower(id)
	for _, family := range visionFamilies {
		if strings.Contains(id, family) {
			return true
		}
	}
	return false
}

// familyPrefix is the short name a family's own models are addressable under, before any
// connection has been renamed.
//
// The prefix is derived from the connection's label, which is right for the names a person
// chooses ("CcDemo", "OcGoDemo") and wrong for the ones a subscription imports: "Claude Code"
// became `claude-code/`, and a connection called "OpenAI" would become `openai/`. Neither is
// what an agent types, and neither is findable in a picker. The two subscriptions people
// reach for most answer to their family: `claude/` and `codex/`.
//
// Empty means "use the label", which is what every key-based connection does.
// cataloguePrefix is the segment a connection's models are listed under. It has to agree
// with the router's own answer, or the id a person copies out of `/v1/models` is one the
// route refuses.
func cataloguePrefix(nick, login, kind, name string) string {
	if nick != "" {
		return nick
	}
	if prefix := familyPrefix(login, kind); prefix != "" {
		return prefix
	}
	return aliasOf(name)
}

func familyPrefix(login, kind string) string {
	switch login {
	case "claude-code":
		return "claude"
	case "codex":
		return "codex"
	}
	switch kind {
	case "anthropic":
		return "claude"
	case "openai":
		return "codex"
	}
	return ""
}

// withQualifiedIDs adds the connection-qualified spelling of every model: `claude/…`,
// `passy/aws-bedrock/…`. The agent list publishes both, because a bare id cannot say which of two
// seats serves it, and the qualified one is what an agent's config has to name. The panel keeps
// bare ids, since it groups rows by connection itself.
func withQualifiedIDs(models []modelEntry) []modelEntry {
	out := make([]modelEntry, 0, len(models)*2)
	for _, model := range models {
		out = append(out, model)
		seen := map[string]bool{}
		for _, ref := range model.Provider {
			// No handle, no second spelling: the vendor's own id is already the address.
			if ref.NoPrefix {
				continue
			}
			alias := ref.Prefix
			if alias == "" {
				alias = aliasOf(ref.Name)
			}
			if alias == "" || seen[alias] {
				continue
			}
			// Already namespaced by this very connection. Passy lists its own catalogue as
			// `passy/Qwen3-Coder-...`, so qualifying it again produced `passy/passy/...`:
			// the same model twice in the picker, once under a name with a doubled segment.
			// The bare id already names this connection, so the second spelling adds nothing.
			if strings.HasPrefix(model.ID, alias+"/") {
				continue
			}
			seen[alias] = true
			qualified := model
			qualified.ID = alias + "/" + model.ID
			// One ref, the connection the id names, so a caller can see whose seat answers.
			qualified.Provider = []providerRef{ref}
			out = append(out, qualified)
		}
	}
	return out
}

func writeCatalogue(w http.ResponseWriter, models []modelEntry, missing []missingProvider, panel bool) {
	if !panel {
		models = withQualifiedIDs(models)
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for _, item := range missing {
			names = append(names, item.String())
		}
		w.Header().Set(MissingHeader, strings.Join(names, ", "))
	}
	writeJSON(w, map[string]any{"data": models})
}

// fetchModels asks one provider what it serves.
func (s *Server) fetchModels(provider settings.Provider) ([]modelEntry, error) {
	// A subscription has no API-shaped list endpoint, but a Codex plan does name what it
	// serves: asking it is the difference between a catalogue and a list of rejections.
	// Claude's login has nothing to ask, so it stays the CLI's own set.
	if provider.Auth == "oauth" {
		if provider.Login == string(oauth.Antigravity) {
			credential, err := s.credential(provider)
			if err == nil && credential.Access != "" {
				if models, err := s.antigravityModels(provider, credential); err == nil && len(models) > 0 {
					return models, nil
				}
			}
		}
		// Claude's plan token does answer a list, at Anthropic's own `/v1/models`, which is
		// where the CLI gets its set. A hardcoded table was standing in for this call and it
		// had gone stale by eleven models: the plan served fourteen, the table named three,
		// and none of the three were in the fourteen.
		if provider.Login == string(oauth.ClaudeCode) {
			credential, err := s.credential(provider)
			if err == nil && credential.Access != "" {
				if models, err := s.claudeModels(provider, credential); err == nil && len(models) > 0 {
					return models, nil
				}
			}
		}
		if provider.Login == string(oauth.Codex) {
			credential, err := s.credential(provider)
			if err == nil && credential.Access != "" {
				if models, err := s.codexModels(provider, credential); err == nil && len(models) > 0 {
					return models, nil
				}
			}
		}
		models := subscriptionModels(provider.Kind)
		if len(models) > 0 {
			return models, nil
		}
		// A subscription whose models this table does not name is still reachable: most of
		// them (Command Code, Kimi, the MiMo plans) expose an OpenAI-shaped `/models` at
		// their base URL. Returning "no key" here made every such row show zero models while
		// the connection itself worked, which read as a broken catalogue rather than as a
		// vendor the hardcoded list had never heard of.
		credential, err := s.credential(provider)
		if err != nil {
			return nil, errNoKey
		}
		return s.listModels(provider, credential.Access)
	}

	secret, err := s.cfg.Keys.Get(provider.KeyID)
	if err != nil || secret == "" {
		return nil, errNoKey
	}
	return s.listModels(provider, secret)
}

// listModels asks a provider's own `/models` for what it serves, with a bearer token.
//
// Shared by the two ways a connection can authenticate: a pasted key and an OpenAI-shaped
// subscription both answer this route with the same shape, so the parsing below is written
// once. A provider with no such route fails here and is named in the catalogue's `missing`
// list rather than being reported as having no models.
func (s *Server) listModels(provider settings.Provider, token string) ([]modelEntry, error) {
	// The route is `/v1/models` on most of these, and `/models` under a base URL that already
	// names its version. Asking only the second is why Command Code and Passy reported no
	// models at all: their bases are `.../provider` and `.../ai`, so `/models` was a 404 on a
	// connection that worked, and the card looked like a Claude-only install.
	body, err := s.getModelsPage(provider, token)
	if err != nil {
		return nil, err
	}

	// OpenAI-shaped, but a bare array is common enough that a provider returning one
	// should not make a card look empty.
	var wrapped struct {
		Data []modelEntry `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Data != nil {
		return wrapped.Data, nil
	}
	var list []modelEntry
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// getModelsPage fetches whichever of the two shapes this provider answers.
func (s *Server) getModelsPage(provider settings.Provider, token string) ([]byte, error) {
	base := strings.TrimSuffix(provider.BaseURL, "/")
	candidates := []string{base + "/v1/models", base + "/models"}
	if strings.HasSuffix(base, "/v1") {
		candidates = []string{base + "/models", base + "/v1/models"}
	}

	// A provider that already ends in a version has one right answer for its model list, and
	// the second spelling is a 404 on every provider checked. Trying it anyway meant a real
	// 401 from the right URL was replaced by a 404 from the wrong one, and the panel said
	// "provider answered 404" about an address nobody typed. (`stripVersionBase` keeps the
	// doubling out of the request path itself; this handles the list.)
	client := &http.Client{Timeout: catalogueTimeout}
	// The second spelling is for one case: the route is not there. A timeout, a refused
	// credential or a broken vendor is a fact about the connection, and trying the other URL
	// after it replaced the real answer with a 404 about an address nobody typed. That is how
	// Passy and Command Code reported "provider answered 404" while serving models fine.
	var lastErr error
	for _, url := range candidates {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			// Never reached, so this says nothing about which spelling is right. Asking the
			// other one turned a slow provider into a 404 about a URL nobody typed.
			return nil, err
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode >= 400 {
			// Not a wrong address: the provider read the request and refused it. Answering
			// with the other spelling would report a 404 about a URL nobody asked for.
			if resp.StatusCode != http.StatusNotFound {
				return nil, &statusError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
			}
			lastErr = &statusError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

// isCatalogueRequest matches both spellings a client may use, and only GET: a POST to
// `/v1/models` is not a thing, and treating it as one would answer a chat request with a
// list.
func isCatalogueRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return r.URL.Path == "/v1/models" || r.URL.Path == "/models"
}

// credentialPresent reports whether the caller tried to authenticate at all, which is what
// separates "asks without a key" from "presents the wrong one".
func credentialPresent(r *http.Request) bool {
	return presentedCredential(r) != ""
}

// providersFor is the scope of one caller: the card's own providers, or everything when
// there is no card (the open list) or the card names none (a card with no restriction).
func providersFor(cfg settings.Settings, card settings.Card) []settings.Provider {
	if len(card.Providers) == 0 {
		enabled := make([]settings.Provider, 0, len(cfg.Providers))
		for _, provider := range cfg.Providers {
			// Limits-only has no address to ask for models, so it is not in any scope.
			if !provider.Disabled && !provider.LimitsOnly {
				enabled = append(enabled, provider)
			}
		}
		return enabled
	}
	allowed := make(map[string]bool, len(card.Providers))
	for _, id := range card.Providers {
		allowed[id] = true
	}
	providers := make([]settings.Provider, 0, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		// Limits-only has no address to ask for models, so it is not in any scope.
		if provider.Disabled || provider.LimitsOnly {
			continue
		}
		if allowed[provider.ID] {
			providers = append(providers, provider)
		}
	}
	return providers
}

// kindsForModel answers "which vendor kind actually lists this model", from the catalogue
// the panel already asked for. Empty when the cache does not cover this card's scope, so a
// request never pays for a catalogue fetch it did not ask for.
//
// This exists because a vendor kind is not the same fact as "who serves this model": two
// Anthropic-shaped connections are both `anthropic`, and an Antigravity model asked with a
// Claude Code seat connected used to be sent to the seat, which answered "model not found"
// about a model this machine does serve.
func (s *Server) kindsForModel(providers []settings.Provider, model string) map[string]bool {
	if len(providers) == 0 {
		return nil
	}
	scope := make([]string, 0, len(providers))
	for _, provider := range providers {
		scope = append(scope, provider.ID)
	}
	sort.Strings(scope)

	key := strings.Join(scope, ",")
	s.cat.mu.Lock()
	if s.cat.kindsKey == key && time.Since(s.cat.kindsAt) < kindsTTL {
		kinds := s.cat.kinds
		s.cat.mu.Unlock()
		return kindsFor(kinds, model)
	}
	s.cat.mu.Unlock()

	// Cold: no ordering this time. Asking every provider from a request made the gateway
	// call upstreams the caller never asked it to call, which is traffic on a plan and an
	// empty-looking test. Warm runs at boot instead.
	return nil
}

// WarmCatalogue builds the routing index in the background, once, for every connection.
//
// It is why a request does not have to fetch a model list: by the time an agent has read
// /v1/models or sent its first request, the index is there.
func (s *Server) WarmCatalogue() {
	// Opt-in: a test's fake upstream counts every call it receives, and a catalogue fetch
	// from a background goroutine is traffic nobody asked for. The real gateway asks for it.
	if !s.cfg.WarmModels || s.cfg.Keys == nil || s.cfg.Store == nil {
		return
	}
	go func() {
		providers := providersFor(s.cfg.Store.Snapshot(), settings.Card{})
		if len(providers) == 0 {
			return
		}
		models, missing := s.collectModels(providers, catalogueRebuildBudget)
		// The boot fetch is where a person's page learns about a dead key first: it runs
		// before any page is opened, so recording the refusal here is what lets the
		// Connections row say so on the first frame instead of after somebody visits Models.
		s.cat.noteRefusals(providers, missing)
		scope := make([]string, 0, len(providers))
		for _, provider := range providers {
			scope = append(scope, provider.ID)
		}
		sort.Strings(scope)
		s.cat.mu.Lock()
		s.cat.key, s.cat.at, s.cat.models, s.cat.missing = strings.Join(scope, ","), time.Now(), models, missing
		s.cat.kindsKey, s.cat.kindsAt, s.cat.kinds = strings.Join(scope, ","), time.Now(), kindIndex(models)
		s.cat.mu.Unlock()
	}()
}

// kindsFor answers the same question against an index already in hand.
func kindsFor(index map[string]map[string]bool, model string) map[string]bool {
	if kinds, ok := index[model]; ok {
		return kinds
	}
	// An agent may send a card prefix with the model id, and the catalogue lists the id the
	// provider itself uses.
	if slash := strings.Index(model, "/"); slash > 0 {
		if kinds, ok := index[model[slash+1:]]; ok {
			return kinds
		}
	}
	return nil
}

func lookupModelEntry(models []modelEntry, id string) (modelEntry, bool) {
	for _, entry := range models {
		if entry.ID == id {
			return entry, true
		}
	}
	return modelEntry{}, false
}

func hasProvider(list []providerRef, id string) bool {
	for _, item := range list {
		if item.ProviderID == id {
			return true
		}
	}
	return false
}

// hasConnection reports whether this connection is already named on the row.
//
// By connection, not by vendor: four connections made by hand all answer to the vendor slug
// "byok", so a vendor comparison kept whichever key answered first and dropped the rest. The
// slug is the fallback for a ref built before connections carried their own id.
func hasConnection(list []providerRef, connID, vendorID string) bool {
	for _, item := range list {
		if item.ConnID != "" && item.ConnID == connID {
			return true
		}
		if item.ConnID == "" && connID == "" && item.ProviderID == vendorID {
			return true
		}
	}
	return false
}
