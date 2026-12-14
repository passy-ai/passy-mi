package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/quota"
)

// planWindowTTL is how long a vendor answer is reused.
//
// The readers borrow another application's credential, and on macOS asking for a Keychain
// item can put a dialog on screen. A panel that refreshed on every render would ask
// repeatedly, so one read serves every render inside the minute.
const planWindowTTL = 60 * time.Second

// planProbeTimeout bounds one provider's read. A vendor that hangs must not hold up the
// other three. It is generous because the read happens behind the cache rather than in front
// of a render: six seconds was short enough that a cold TLS connection to Google, which this
// vendor asks twice, timed out on every launch and left the row saying so.
const planProbeTimeout = 20 * time.Second

// planReader is one vendor's reader, named the way the panel names a connection.
type planReader struct {
	name   string
	reader quota.Reader
}

// planCache is per-server so two gateways in one process (a test and the app) do not serve
// each other's windows.
type planCache struct {
	mu      sync.Mutex
	at      time.Time
	payload planPayload
	// good is the last answer a vendor gave, per vendor. A read that times out is a fact
	// about one request, not about the plan: erasing a window the vendor reported a minute
	// ago turned three working rows into "the vendor did not answer in time" and left them
	// that way for a minute. A failure only wins when there is nothing to keep, or when what
	// is kept is old enough to be a guess.
	good   map[string]planProvider
	goodAt map[string]time.Time
	// refreshing is the single flight. A read that is already running is not started again,
	// so a panel polling every thirty seconds cannot ask four vendors for four plans four
	// times a minute.
	refreshing bool
}

// planKeep is how long a vendor's last answer may stand in for a read that failed. Long
// enough to ride out a slow minute, short enough that a plan change is not hidden by it.
const planKeep = 10 * time.Minute

type planPayload struct {
	Providers []planProvider `json:"providers"`
}

type planProvider struct {
	Provider string         `json:"provider"`
	Account  string         `json:"account,omitempty"`
	Plan     string         `json:"plan,omitempty"`
	Windows  []quota.Window `json:"windows"`
	// Error is present when this vendor could not be read. The other providers still
	// answer: one signed-out CLI must not empty the whole page.
	Error string `json:"error,omitempty"`
	// ValueUSD is what this provider's tokens would have cost at published pay-per-token rates
	// this month. An equivalent, never a payment, and nil when nothing was priced.
	ValueUSD *float64 `json:"value_usd,omitempty"`
	// UnpricedTokens is how many tokens this month had no published price, so ValueUSD is a
	// floor rather than a total.
	UnpricedTokens int64 `json:"unpriced_tokens,omitempty"`
	// Observed is when a response through this gateway last reported a limit for one of this
	// vendor's connections. Passive and independent of Error: a vendor can refuse to answer a
	// usage request while its own refusals still say when the window resets.
	Observed string `json:"observed_at,omitempty"`
}

// plan is GET /v1/usage/plan: the allowance each subscription plan has left.
//
// This is a different question from /v1/usage/limits, which counts what this gateway has
// spent. A plan window is the vendor's own number, read from the vendor, and the two are
// never mixed in one list: one is a cap the user set, the other is a cap they pay for.
func (s *Server) plan(w http.ResponseWriter, r *http.Request) {
	payload := s.planWindows()
	writeJSON(w, payload)
}

// planWindows answers from the cache and refreshes behind it.
//
// The vendors are asked out of band. A read takes a second or five, and the panel asks for the
// plan on every poll: waiting for four vendors before drawing a row is what made a slow one
// look like a broken one. The answer is the cache, stale or not, and a stale cache starts one
// background read. On a cold start there is nothing cached and the answer is empty, which the
// panel reads as "not reported yet" rather than as "no limits" because it keeps the last plan
// it saw on disk.
func (s *Server) planWindows() planPayload {
	s.planCache.mu.Lock()
	defer s.planCache.mu.Unlock()
	fresh := time.Since(s.planCache.at) < planWindowTTL
	if !fresh && !s.planCache.refreshing {
		s.planCache.refreshing = true
		go s.refreshPlan()
	}
	return s.planCache.payload
}

// refreshPlan is the background half. It reads every vendor, keeps the ones that answered and
// replaces the cache, all under the lock only for the final write.
func (s *Server) refreshPlan() {
	readers := s.planReaders()
	providers := make([]planProvider, len(readers))
	var wait sync.WaitGroup
	for index, entry := range readers {
		wait.Add(1)
		go func(index int, entry planReader) {
			defer wait.Done()
			providers[index] = readPlan(entry)
		}(index, entry)
	}
	wait.Wait()

	s.planCache.mu.Lock()
	defer s.planCache.mu.Unlock()
	defer func() { s.planCache.refreshing = false }()
	providers = s.keepLastGood(providers)
	providers = s.withObservedQuotas(providers)
	providers = s.withValue(providers)
	s.planCache.payload = planPayload{Providers: providers}
	s.planCache.at = time.Now()
}

// keepLastGood replaces a failed read with what this vendor last answered.
//
// Called with the cache lock held. A vendor that answers clears its entry, so the next failure
// starts from a real number rather than from another failure.
func (s *Server) keepLastGood(providers []planProvider) []planProvider {
	if s.planCache.good == nil {
		s.planCache.good = map[string]planProvider{}
		s.planCache.goodAt = map[string]time.Time{}
	}
	out := make([]planProvider, len(providers))
	for i, provider := range providers {
		if provider.Error == "" || len(provider.Windows) > 0 {
			s.planCache.good[provider.Provider] = provider
			s.planCache.goodAt[provider.Provider] = time.Now()
			out[i] = provider
			continue
		}
		kept, ok := s.planCache.good[provider.Provider]
		if !ok || len(kept.Windows) == 0 ||
			time.Since(s.planCache.goodAt[provider.Provider]) > planKeep {
			// Nothing kept, or what is kept is old enough to be a guess. The refusal is the
			// honest answer.
			delete(s.planCache.good, provider.Provider)
			out[i] = provider
			continue
		}
		// The window stays, the refusal is dropped: this is a number the vendor itself
		// reported, and the row is about the plan, not about the last request.
		kept.Error = ""
		out[i] = kept
	}
	return out
}

// newPlanReaders is a variable so a test can read its own fixtures without a Keychain
// prompt or a vendor request. The default is the real set.
var newPlanReaders = func() []planReader { return nil }

// planReadersFor is the real set, built per server so a reader can borrow the credential this
// app already refreshed.
func (s *Server) planReadersFor() []planReader {
	claude := quota.NewClaudeReader()
	// The pool copy is only a fallback. A connection imported into this app keeps its own login,
	// the one the proxy refreshes on a 401, and that copy is alive while a dead pooled refresh
	// token is not: the reader reported "invalid_grant" about a seat that was serving requests.
	claude.Token = func() (string, error) { return s.planToken("claude") }
	// Same for Antigravity: signing in through this app stores the login here and in the pool,
	// and a Google token from the app is the one a fresh consent produced.
	antigravity := quota.NewAntigravityReader()
	antigravity.Token = func() (string, error) { return s.planToken("antigravity") }
	// These three are pasted tokens rather than logins on this machine, so the token stored on
	// the connection is the only one that can read the plan.
	cursor := quota.NewCursorReader()
	cursor.Token = func() (string, error) { return s.planToken("cursor") }
	cline := quota.NewClineReader()
	cline.Token = func() (string, error) { return s.planToken("cline") }
	kiro := quota.NewKiroReader()
	kiro.Token = func() (string, error) { return s.planToken("kiro") }
	// Devin answers in protobuf over Connect-RPC and reports a daily and a weekly quota with the
	// vendor's own reset stamps, so its two windows need no arithmetic of ours.
	devin := quota.NewDevinReader()
	devin.Token = func() (string, error) { return s.planToken("devin") }
	// Command Code's plan is a key, and the two windows are on the alpha billing routes its own
	// CLI reads. It is asked the same way as the pasted-token rows above.
	commandCode := quota.NewCommandCodeReader()
	commandCode.Token = func() (string, error) { return s.planToken("commandcode") }
	// OpenCode Go publishes no usage route at all (every spelling under the inference base is a
	// 404), so its plan is read from OpenCode's own database, which records the cost of every
	// message. No token: the numbers are already on the machine.
	openCodeGo := quota.NewOpenCodeGoReader()
	// Codex's token is the one that dies quietly. The CLI refreshes its own copy only while it
	// is running, so the plan of a machine whose CLI has been closed read 401 for a seat that
	// still worked. The connection's copy is the one with a refresh behind it.
	codex := quota.NewCodexReader()
	codex.Token = func() (string, error) { return s.planToken("codex") }
	return []planReader{
		{name: "claude", reader: claude},
		{name: "codex", reader: codex},
		{name: "gemini", reader: quota.NewGeminiReader()},
		{name: "copilot", reader: quota.NewCopilotReader()},
		{name: "antigravity", reader: antigravity},
		{name: "cursor", reader: cursor},
		{name: "cline", reader: cline},
		{name: "kiro", reader: kiro},
		{name: "devin", reader: devin},
		{name: "commandcode", reader: commandCode},
		{name: "opencode-go", reader: openCodeGo},
	}
}

// planReaders is the set of vendors this machine could plausibly have a plan for. Each
// reader decides for itself whether a login exists; a missing one is reported, not hidden.
func (s *Server) planReaders() []planReader {
	if readers := newPlanReaders(); len(readers) > 0 {
		return readers
	}
	return s.planReadersFor()
}

// planToken is the access token this app would use for a subscription right now, which is the
// only claim whose freshness has been proven: the proxy refreshes it when the provider refuses.
func (s *Server) planToken(vendor string) (string, error) {
	if s.cfg.Store == nil {
		return "", errors.New("no connection store")
	}
	for _, connection := range s.cfg.Store.Snapshot().Providers {
		if connection.Disabled || vendorKey(connection) != vendor {
			continue
		}
		// A key is a pasted secret with no login behind it, so it is in the key store rather
		// than in a bundle this app refreshes. Both the limits-only clients and a plan sold as
		// a key read their own usage with it: Command Code's plan is asked of its billing
		// routes with the very key that serves requests, and skipping it here meant the row
		// was never asked at all.
		if connection.Auth != "oauth" {
			if s.cfg.Keys == nil {
				continue
			}
			if secret, err := s.cfg.Keys.Get(connection.KeyID); err == nil && secret != "" {
				return secret, nil
			}
			continue
		}
		credential, err := s.credential(connection)
		if err != nil {
			continue
		}
		if credential.Access != "" {
			return credential.Access, nil
		}
	}
	return "", fmt.Errorf("no %s subscription connection is signed in", vendor)
}

// vendorSentence prefixes a reader's error with its vendor exactly once.
//
// Readers name their vendor themselves, and some wrap an error that already names it, so the
// panel showed "claude: claude: the pooled login expired". The sentence is the part a person
// reads; the repetition made a bug report look like a bug.
func vendorSentence(vendor, message string) string {
	prefix := vendor + ": "
	for strings.HasPrefix(message, prefix) {
		message = strings.TrimPrefix(message, prefix)
	}
	return prefix + message
}

// readPlan gives one reader its own deadline. The context is not passed into the readers
// themselves — they hold an http.Client and a file read, and cancelling those mid-flight
// buys nothing the timeout does not.
func readPlan(entry planReader) planProvider {
	done := make(chan planProvider, 1)
	go func() {
		windows, err := entry.reader.Windows()
		provider := planProvider{Provider: entry.name, Windows: windows}
		if err != nil {
			// The readers name their own vendor, because a reader is also used on its own in
			// tests and logs. Repeating the name here produced "claude: claude: ...".
			provider.Error = vendorSentence(entry.name, err.Error())
		}
		if len(windows) > 0 {
			provider.Account = windows[0].Account
			provider.Plan = windows[0].Plan
		}
		done <- provider
	}()
	select {
	case provider := <-done:
		return provider
	case <-time.After(planProbeTimeout):
		// Short on purpose: this sentence is a row's sub-line, and the row truncates it at the
		// end. "the vendor did not answer in time" arrived as "the vendor did not answer in…",
		// which reads as a bug in the panel rather than as a slow vendor.
		return planProvider{Provider: entry.name, Error: "no answer in time"}
	}
}
