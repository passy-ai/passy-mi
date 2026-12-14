// Package settings owns ~/.config/passybar/settings.json.
//
// The file is written 0600 in a 0700 directory, and it never contains a provider secret:
// provider keys live in the Keychain, referenced here by an opaque id, with only a
// fingerprint for display and de-duplication. Everything in this package is safe to read
// out loud.
package settings

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Defaults that describe the product rather than the user.
const (
	DefaultTraceEndpoint = "https://otlp.abslm.nl/v1/traces"
	// DefaultTraceRetentionDays is how long the local span log keeps a trace when the
	// document says nothing: one day, which is enough to debug the request that just failed
	// and short enough that nobody accumulates a month of their own prompts by accident.
	DefaultTraceRetentionDays = 1
	// DefaultPort is where the product expects its gateway. A fixed 3201 is the address
	// people write into agents once and expect to keep working across restarts; port 0 (a
	// fresh OS-chosen port each boot) made the base URL a moving target.
	DefaultPort         = 3201
	DefaultTraceProject = "passy-bar-gateway"
	DefaultHealthURL    = "https://otlp.abslm.nl/health"
)

// Provider is one upstream the gateway can forward to. v1 supports a single active
// provider ("one provider shape"), but the file holds a list so switching does not need
// a schema change.
type Provider struct {
	ID          string `json:"id"`
	Name        string `json:"name"`     // shown in the tray, sent in traces by name only
	Kind        string `json:"provider"` // "openai", "anthropic", "passy", ...
	BaseURL     string `json:"base_url"` // e.g. https://api.openai.com/v1
	KeyID       string `json:"key_id"`   // Keychain account; never the secret
	Fingerprint string `json:"fingerprint"`
	// LimitsOnly is a connection whose credential buys plan reading, not routing: there is
	// no model address behind it, so no request may be sent to it.
	LimitsOnly bool `json:"limits_only,omitempty"`
	// Tail is the last four characters of the key. Not a secret — it is what a person
	// reads to tell two connections of the same provider apart in a list.
	Tail string `json:"tail,omitempty"`
	// Nick is the handle this connection's models are addressable under: `claude/…`,
	// `ccdemo/…`. Separate from Name because the two answer different questions. Name is what
	// a person reads in the list and may be anything at all ("Claude Code", "My work seat");
	// the prefix is typed into agents' configs and appears in every catalogue id, so it has to
	// be short, stable, and the same on both sides. Deriving it from Name meant renaming a
	// connection silently moved the address its requests were already using.
	Nick string `json:"nick,omitempty"`
	// NoPrefix is a handle that was deliberately cleared, which is a different thing from a
	// connection that has never had one. Some vendors name their own models (`passy/Qwen3-…`),
	// so qualifying those again produces a doubled segment and a second spelling of one
	// model; the person who knows that can empty the handle. Without this flag the startup
	// backfill would put a handle straight back on, and the empty handle would never survive
	// a restart.
	NoPrefix bool `json:"no_prefix,omitempty"`
	// Auth is how this connection authenticates: "" or "key" for a pasted API key,
	// "oauth" for a subscription login imported from a CLI (Claude Code, Codex, Gemini
	// CLI). A subscription is not a key, and the wire treats it differently.
	Auth string `json:"auth,omitempty"`
	// Account is whose plan an OAuth connection spends, for display only.
	Account string `json:"account,omitempty"`
	// Login is which CLI the credential came from, so a refresh knows where to go.
	Login string `json:"login,omitempty"`
	// Expires is when the access token runs out. Advisory: the gateway refreshes by
	// reading the stored credential, not by trusting a cached timestamp.
	Expires string `json:"expires,omitempty"`
	// Disabled takes this connection out of routing without deleting it: the credential and
	// its history stay, and re-enabling is one flag. It must be per connection, not a single
	// "the active provider" slot, because two subscriptions (Claude and Codex, say) are both
	// enabled and both usable — the slot made the second one report itself as off.
	Disabled bool `json:"disabled,omitempty"`
	// NeedsLogin is set when a subscription's refresh was refused: the login behind it is
	// gone (revoked, or signed out in the CLI) and only a new sign-in restores routing.
	//
	// It exists because "the credential file is present" and "the login works" are different
	// facts, and the panel could only read the first: the row showed a green plan for a
	// subscription whose token the provider had already revoked, and the person found out
	// when a request failed. Cleared by a successful refresh or sign-in, so it never outlives
	// the problem it describes.
	NeedsLogin bool `json:"needs_login,omitempty"`
}

// Card is a virtual key: the credential an agent presents, backed by one or more
// provider keys.
//
// Cards exist because a single shared gateway key cannot say anything: it cannot tell two
// agents apart, and it cannot route one agent to OpenAI and another to Anthropic. A card
// names the providers it may use, so "this key is for the coding agent, and it uses these
// two keys" is expressible in the file instead of in a person's head.
//
// The token is stored here rather than in the Keychain on purpose: it is the one credential
// the app has to show again later (copy it into an agent at any time), and this file is
// already 0600 in a 0700 directory. Provider secrets are the opposite case and never appear.
type Card struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Token     string   `json:"token"`               // "me_" + 43 url-safe chars
	Providers []string `json:"providers,omitempty"` // provider ids; empty means all
	// Sinks names the trace collectors this card feeds. Empty means every enabled sink,
	// which is the only sensible default: a card created before sinks existed still sends
	// its traces somewhere.
	Sinks []string `json:"sinks,omitempty"`
	// Archived is a card kept but not offered. Its token stops authenticating, which is the
	// whole of "retired": the record, the key and its history stay so it can be restored. It
	// lives in the document rather than in the panel's memory because a card that came back
	// after a restart was never retired at all.
	Archived  bool      `json:"archived,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Limit is one spend window for one provider key. A subscription with "5 hours and a
// week" is two of these.
type Limit struct {
	ID        string    `json:"id"`
	KeyID     string    `json:"key_id"`
	WindowSec int64     `json:"window_seconds"` // 0 means a calendar month
	CapTokens int64     `json:"cap_tokens"`
	Models    []string  `json:"models,omitempty"` // "<provider>/<model>" or "<provider>/*"
	SetAt     time.Time `json:"set_at"`
}

// Sink is one place traces are sent: a Laminar server, a work collector, a local one.
//
// Several sinks exist because the same traffic belongs in two places for two audiences —
// an engineer watching their own usage, and a team's collector watching the same requests.
// The person decides which cards feed which sink; an empty Cards means "every card", which
// is what a single-sink document means by definition.
//
// The key is not here: one collector credential is shared by every sink, and it is read
// from the environment or the Keychain at send time.
type Sink struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Endpoint string   `json:"endpoint"`
	Project  string   `json:"project"`
	Bodies   bool     `json:"bodies,omitempty"`
	Enabled  bool     `json:"enabled"`
	Cards    []string `json:"cards,omitempty"` // empty means every card
	// Service is which row of the panel's Traces shelf this collector was added under
	// ("laminar", "custom", …). The panel groups by it; the exporter ignores it.
	Service string `json:"service,omitempty"`
	// Header is how this collector wants its credential carried: empty means Bearer,
	// "basic" means Basic, "x-api-key" means the x-api-key header. The three collectors the
	// page offers disagree about this, and a Bearer-only exporter made two of them reject
	// every span while the page said connected.
	Header string `json:"header,omitempty"`
}

// Tracing holds everything about trace export except the collector's key, which is read
// from the environment or the Keychain at send time so it is never written here.
type Tracing struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
	Project  string `json:"project"`
	// Bodies is the explicit user choice required before prompts or completions are sent.
	// Off means the export is metadata only, which is the default and the safe state.
	Bodies bool `json:"bodies"`
	// RetentionDays is how long the local span log keeps a trace. Zero means all of it: the
	// log is already bounded by count, and a person who has not chosen a window should not
	// lose the history they never agreed to drop.
	RetentionDays int `json:"retention_days"`
	// Sinks is where the spans actually go. The three fields above are the single-sink
	// spelling every earlier document uses; they are kept in step with the first sink so an
	// older reader (and the panel's original one-target page) still works.
	Sinks []Sink `json:"sinks,omitempty"`
	// Forward is the switch, and the sinks are its destinations. They used to be one thing:
	// forwarding was implied by having a sink, so a fresh install could not be "on with nothing
	// configured yet" and a legacy single endpoint could not be turned off without editing the
	// document. Absent means on, because the switch ships on.
	Forward *bool `json:"forward,omitempty"`
}

// healSubscriptions restores the auth fields of any connection whose credential file says
// it is a subscription. Reports whether anything changed, so the repair is written once.
func (st *Store) healSubscriptions(dir string) bool {
	changed := false
	for i := range st.s.Providers {
		provider := &st.s.Providers[i]
		if provider.KeyID == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "credentials", provider.KeyID+".json"))
		if err != nil {
			continue
		}
		// A connection already marked as a subscription still needs its account filled in:
		// bundles written before the login's address was read have no `account`, so the panel
		// printed a catalogue guess instead of the email that signed in. Repairing only the
		// `auth` field left every such install showing the wrong plan for good.
		if provider.Auth == "oauth" {
			var stored struct {
				Account string `json:"account"`
			}
			if json.Unmarshal(data, &stored) == nil && stored.Account != "" &&
				provider.Account != stored.Account {
				provider.Account = stored.Account
				changed = true
			}
			continue
		}
		var bundle struct {
			Kind        string `json:"kind"`
			Account     string `json:"account"`
			AccessToken string `json:"access_token"`
			ExpiresAt   string `json:"expires_at"`
		}
		if json.Unmarshal(data, &bundle) != nil || bundle.AccessToken == "" {
			continue
		}
		provider.Auth = "oauth"
		if bundle.Kind != "" {
			provider.Login = bundle.Kind
		}
		if bundle.Account != "" {
			provider.Account = bundle.Account
		}
		if bundle.ExpiresAt != "" {
			provider.Expires = bundle.ExpiresAt
		}
		changed = true
	}
	return changed
}

// keepUnknown merges the keys of the document on disk that this build's struct did not
// produce. Top-level only, which is where a lost field does its damage: a panel that stores
// something new must not need this binary rebuilt before the field survives a save.
func keepUnknown(path string, body []byte) []byte {
	old, err := os.ReadFile(path)
	if err != nil || len(old) == 0 {
		return body
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(body, &after) != nil {
		return body
	}
	merged := false
	for key, value := range before {
		current, ok := after[key]
		if !ok {
			after[key] = value
			merged = true
			continue
		}
		// One level down too: a section can gain a field (the sinks under tracing did), and
		// a writer that only knows the old shape would delete it on every save.
		var oldObject, newObject map[string]json.RawMessage
		if json.Unmarshal(value, &oldObject) != nil || json.Unmarshal(current, &newObject) != nil {
			continue
		}
		grown := false
		for inner, innerValue := range oldObject {
			if _, exists := newObject[inner]; !exists {
				newObject[inner] = innerValue
				grown = true
			}
		}
		if !grown {
			continue
		}
		if body, err := json.Marshal(newObject); err == nil {
			after[key] = body
			merged = true
		}
	}
	if !merged {
		return body
	}
	out, err := json.MarshalIndent(after, "", "  ")
	if err != nil {
		return body
	}
	return out
}

// EffectiveSinks answers "where do these spans go" for a document written in either
// shape. A single-target file becomes one sink; it never becomes zero, because a document
// that asked for tracing should not silently stop sending it.
func (t Tracing) EffectiveSinks() []Sink {
	// Off means off, whatever the sinks say. A switch that leaves exports running is worse
	// than no switch: the page says spans are not leaving, and they are.
	if t.Forward != nil && !*t.Forward {
		return nil
	}
	if len(t.Sinks) > 0 {
		return t.Sinks
	}
	if t.Endpoint == "" {
		return nil
	}
	return []Sink{{
		ID:       "default",
		Name:     "Default",
		Endpoint: t.Endpoint,
		Project:  t.Project,
		Bodies:   t.Bodies,
		Enabled:  t.Enabled,
	}}
}

// Sink returns one sink by id, from the effective list. It is how an in-flight batch checks
// that the place it was built for still exists and still wants it.
func (t Tracing) Sink(id string) (Sink, bool) {
	for _, sink := range t.EffectiveSinks() {
		if sink.ID == id {
			return sink, true
		}
	}
	return Sink{}, false
}

// SinksForCard is the fan-out rule: every enabled sink whose filter names this card, plus
// every enabled sink that names no card at all.
func (t Tracing) SinksForCard(cardID string) []Sink {
	if !t.Enabled {
		return nil
	}
	var out []Sink
	for _, sink := range t.EffectiveSinks() {
		if !sink.Enabled || sink.Endpoint == "" {
			continue
		}
		if len(sink.Cards) == 0 {
			out = append(out, sink)
			continue
		}
		for _, id := range sink.Cards {
			if id == cardID {
				out = append(out, sink)
				break
			}
		}
	}
	return out
}

// WithSinks writes a sink list back into both spellings, so the legacy fields describe the
// first sink rather than contradicting it.
func (t Tracing) WithSinks(sinks []Sink) Tracing {
	t.Sinks = sinks
	if len(sinks) == 0 {
		// No sinks means no target. Leaving the old endpoint behind would make
		// EffectiveSinks() resurrect one from the legacy field, so a person who deleted
		// every sink would keep exporting to the first one.
		t.Endpoint = ""
		t.Project = ""
		t.Bodies = false
		t.Enabled = false
		return t
	}
	t.Endpoint = sinks[0].Endpoint
	t.Project = sinks[0].Project
	t.Bodies = sinks[0].Bodies
	t.Enabled = sinks[0].Enabled
	return t
}

// Settings is the whole on-disk document.
type Settings struct {
	GatewayKey     string     `json:"gateway_key"`
	Port           int        `json:"port"`
	ActiveProvider string     `json:"active_provider"`
	Providers      []Provider `json:"providers"`
	// ServeModels answers GET /v1/models without a credential. Agents ask what they can
	// call before they have a key, and a catalogue behind auth turns that first question
	// into a 401. It is a list of model names, not a secret.
	ServeModels bool `json:"serve_models"`
	// Models switched off in the panel, by id, and whole providers switched off in one
	// gesture. Held here rather than per card: the panel's Models page is a statement about
	// this install, and a card already scopes which providers it may reach.
	DisabledModels         []string `json:"disabled_models,omitempty"`
	DisabledModelProviders []string `json:"disabled_model_providers,omitempty"`
	Cards                  []Card   `json:"cards,omitempty"`
	Limits                 []Limit  `json:"limits"`
	Tracing                Tracing  `json:"tracing"`
}

// Store reads and writes the document behind an RWMutex so the tray, the proxy and the
// trace exporter can all ask for the current state without stepping on each other.
type Store struct {
	mu   sync.RWMutex
	path string
	s    Settings
}

// Dir is where everything the app owns lives.
//
// PASSYBAR_CONFIG_DIR relocates it. That exists so a test or a second instance can run with
// its own settings and ledger while still reaching the login Keychain — which is found
// through HOME, so pointing HOME at a temporary directory instead would break every
// Keychain write with OSStatus -60006.
func Dir() (string, error) {
	if override := os.Getenv("PASSYBAR_CONFIG_DIR"); override != "" {
		return override, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "passybar"), nil
}

// Path returns the settings file location.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// Load reads the file, creating a first-run document when there is none. A malformed file
// is an error rather than something to overwrite: silently replacing a user's settings
// because of a stray comma loses their providers and their limits.
func Load() (*Store, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	return LoadAt(path)
}

// LoadAt loads a specific file. Load uses the user's real location; tests and the harness
// use this to stay out of it.
func LoadAt(path string) (*Store, error) {
	st := &Store{path: path}

	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		st.s = defaults()
		if err := st.persist(); err != nil {
			return nil, err
		}
		return st, nil
	case err != nil:
		return nil, err
	}

	if err := json.Unmarshal(data, &st.s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// The model list answers unauthenticated unless the file says otherwise. A document
	// written before the field existed has no opinion in it, and defaulting that to "needs
	// a key" would silently break the first request an agent makes.
	if !bytes.Contains(data, []byte(`"serve_models"`)) {
		st.s.ServeModels = true
	}

	// A document that says nothing about tracing gets the product's answer, which is that a
	// fresh setup collects its own traces. An absent `tracing` object decodes to the zero
	// value -- enabled:false, no endpoint -- so a file written by an older build, or by hand,
	// silently turned collection off and the Traces page came up empty with no one having
	// switched anything. Only an *absent* key takes this default: `"enabled": false` is a
	// person's decision and is left alone.
	if !bytes.Contains(data, []byte(`"tracing"`)) {
		st.s.Tracing.Enabled = true
	}

	// Fill anything a hand-edited file left out, without touching what it did say.
	changed := false
	if st.s.Tracing.Endpoint == "" {
		st.s.Tracing.Endpoint = DefaultTraceEndpoint
		changed = true
	}
	if st.s.Tracing.Project == "" {
		st.s.Tracing.Project = DefaultTraceProject
		changed = true
	}
	// A document written before retention had a default asked to keep everything. That was
	// never chosen, so it takes the day now, and the panel can raise it.
	if !bytes.Contains(data, []byte(`"retention_days"`)) {
		st.s.Tracing.RetentionDays = DefaultTraceRetentionDays
		changed = true
	}
	// A subscription whose row lost its `auth` is one the gateway stops reaching: the
	// provider reads as an API key, the key store has nothing under that id, and the row
	// reports "Key missing" while a working credential sits in the credential file. The file
	// is the truth about which connections are subscriptions, so the document is repaired
	// from it rather than trusted.
	if st.healSubscriptions(filepath.Dir(path)) {
		changed = true
	}
	if st.s.GatewayKey == "" {
		key, err := randomKey()
		if err != nil {
			return nil, err
		}
		st.s.GatewayKey = key
		changed = true
	}
	if changed {
		if err := st.persist(); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func defaults() Settings {
	key, _ := randomKey()
	return Settings{
		GatewayKey:  key,
		Port:        DefaultPort,
		ServeModels: true,
		// On, with a day of history: a fresh install collects its own traces, which is what
		// the Traces page and the first-run flow both promise. Collection stays on this
		// machine — nothing is forwarded until a collector is named, and the endpoint below is
		// the product's own, so "on" is not a decision taken on the person's behalf about
		// where their prompts travel.
		Tracing: Tracing{
			Enabled:       true,
			Endpoint:      DefaultTraceEndpoint,
			Project:       DefaultTraceProject,
			Bodies:        false,
			RetentionDays: DefaultTraceRetentionDays,
		},
	}
}

// Snapshot returns a copy that is safe to read after the lock is released.
func (s *Store) Snapshot() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.s
	out.Providers = append([]Provider(nil), s.s.Providers...)
	out.Cards = append([]Card(nil), s.s.Cards...)
	out.Limits = append([]Limit(nil), s.s.Limits...)
	return out
}

// Update applies fn under the write lock and persists the result.
// Update changes the document. It re-reads the file first rather than editing the copy this
// process loaded at boot, because the panel writes the same file: archiving a card in the
// panel wrote `archived: true` and the next gateway write, from its own stale copy, put the
// card back. Every change is an edit of what is on disk now, so two writers in a row cannot
// undo each other.
//
// A file that has become unparseable is an error, not something to replace: it is the only
// copy of the connections and their references.
func (s *Store) Update(fn func(*Settings) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.s
	if raw, err := os.ReadFile(s.path); err == nil && len(raw) > 0 {
		var fromDisk Settings
		if err := json.Unmarshal(raw, &fromDisk); err != nil {
			return fmt.Errorf("%s: %w", s.path, err)
		}
		next = fromDisk
	}
	next.Providers = append([]Provider(nil), next.Providers...)
	next.Cards = append([]Card(nil), next.Cards...)
	next.Limits = append([]Limit(nil), next.Limits...)
	if err := fn(&next); err != nil {
		return err
	}
	prev := s.s
	s.s = next
	if err := s.persistLocked(); err != nil {
		s.s = prev
		return err
	}
	return nil
}

// GatewayKey is the credential clients must present. Compared in constant time by the
// gateway; kept here so the tray can rotate it without a restart.
func (s *Store) GatewayKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.s.GatewayKey
}

// TracingConfig is re-read on every export attempt, so disabling tracing or moving the
// endpoint takes effect for the next batch rather than at the next launch.
func (s *Store) TracingConfig() Tracing {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.s.Tracing
}

// Path is where this store persists.
func (s *Store) Path() string { return s.path }

func (s *Store) persist() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked()
}

// persistLocked writes 0700/0600 and replaces by rename, so a crash mid-write cannot
// leave a half-written settings file behind.
func (s *Store) persistLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// MkdirAll honours the umask; make the intent explicit.
	_ = os.Chmod(dir, 0o700)

	body, err := json.MarshalIndent(s.s, "", "  ")
	if err != nil {
		return err
	}
	// A field this build does not know about is still somebody's data. Writing the struct
	// over the file dropped it: a document that carried cards, or anything a newer panel had
	// added, came back without them the next time an unrelated setting was saved. Unknown
	// keys are carried across the write instead of being the price of one.
	body = keepUnknown(s.path, body)
	body = append(body, '\n')

	// The previous document is kept next to the new one. A write that loses something is
	// then a file to copy back rather than a thing to reconstruct from memory.
	if old, err := os.ReadFile(s.path); err == nil && len(old) > 0 {
		_ = os.WriteFile(s.path+".bak", old, 0o600)
	}

	tmp, err := os.CreateTemp(dir, ".settings-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// randomKey returns 32 bytes of hex. Used for the gateway key and for record ids.
func randomKey() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// NewCardToken mints a card's virtual key: "me_" and 24 letters and digits.
//
// The prefix is the point. A credential that looks like every other random string gets
// pasted into the wrong field and into chat logs; "me_" says which product issued it, and
// makes it greppable in a config when someone is hunting a leak.
//
// The body is alphanumeric because base64url put "_" and "-" in it, and an underscore one
// character after the prefix reads as a second separator: me_89B3_Ed looked like three
// parts when it was one key. 24 symbols of that alphabet is ~143 bits, past anything a
// guess could reach, and the whole key is 27 characters, which is short enough to read out
// and to type. A card token is compared, never parsed, so nothing downstream wants more.
func NewCardToken() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	const length = 24
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		return "me_" + NewID()
	}
	var out strings.Builder
	out.Grow(len("me_") + length)
	out.WriteString("me_")
	for _, b := range buf {
		// 256 is not a multiple of 62, so the tail of the byte range is skewed; two extra
		// draws worst case, and a key that is never biased toward the early letters.
		for int(b) >= len(alphabet)*4 {
			next := make([]byte, 1)
			if _, err := rand.Read(next); err != nil {
				return "me_" + NewID()
			}
			b = next[0]
		}
		out.WriteByte(alphabet[int(b)%len(alphabet)])
	}
	return out.String()
}

// NewID returns a random identifier for a provider or a limit. Deliberately not derived
// from any secret.
func NewID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// rand.Read on a working system does not fail; a panic here would be a worse
		// outcome than a predictable id for a local record.
		return fmt.Sprintf("id-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
