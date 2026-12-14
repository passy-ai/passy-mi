// Package limits is the local ledger and the admission rule behind "subscription".
//
// There is no billing server. A subscription is a cap in tokens over a window, checked
// against an append-only log of what this machine actually sent, plus reservations for
// requests that are still in flight. Without the reservations, ten parallel requests all
// pass a check that only one of them should.
//
// The log is append-only by construction: correcting a mistake means writing another
// record, never rewriting history. That matters because the same file is the evidence for
// every number the tray shows.
package limits

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
	"github.com/mnfst/llm-gateway/internal/store"
)

// Record is one completed completion. It is written once, when the response has ended.
type Record struct {
	At    time.Time `json:"at"`
	KeyID string    `json:"key_id"`
	// CardID is the virtual key the request came in on. KeyID says which provider key was
	// spent; only the card says which agent spent it, and the panel groups by that.
	CardID   string `json:"card_id,omitempty"`
	Provider string `json:"provider"`
	// Session is the agent's own session id, read from the header it already sends. It groups
	// the requests of one run, which is the unit an agent debugs by; the request id is only a
	// fallback for a tool that sends nothing better.
	Session      string `json:"session,omitempty"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	// Cache tokens are billed differently and are the difference between a cheap request
	// and an expensive one; a ledger that folds them into input cannot answer "what did
	// caching save me" or even "what did I send".
	CacheRead   int64 `json:"cache_read_tokens,omitempty"`
	CacheCreate int64 `json:"cache_write_tokens,omitempty"`
	// CostMicros is what these tokens would have cost at published pay-per-token prices, in
	// millionths of a dollar. Priced distinguishes a real zero (a free model) from an unknown
	// price, because the two must never look alike on a page about money.
	CostMicros int64  `json:"cost_micros,omitempty"`
	Priced     bool   `json:"priced,omitempty"`
	Status     int    `json:"status"`
	Streamed   bool   `json:"streamed"`
	TraceID    string `json:"trace_id,omitempty"`
	// Estimated marks a record whose token count was derived from bytes because the
	// provider never reported usage. Kept separate from a reported number so the two are
	// never confused when someone audits the ledger.
	Estimated bool `json:"estimated,omitempty"`
}

// Tokens is the quantity every limit is expressed in.
func (r Record) Tokens() int64 { return r.InputTokens + r.OutputTokens }

// Ledger is the in-memory index over usage.jsonl plus the reservation table.
type Ledger struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	db       *store.DB
	records  []Record
	reserved map[string]int64 // limit id -> tokens held by in-flight requests
}

// Open loads the ledger, replaying the file into memory. A malformed line is skipped
// rather than fatal: one truncated write must not stop the app from starting, and the
// cost of skipping is a slightly under-counted window, not a wrong cap.
func Open(path string) (*Ledger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &Ledger{path: path, reserved: map[string]int64{}}

	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			var r Record
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				continue
			}
			l.records = append(l.records, r)
		}
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.file = f
	return l, nil
}

// UseDB points the ledger at the database. Writes then go to the table as well as the
// append handle, and the records loaded at startup are the table's, not the file's: the
// database is what survives, and the file is history it has already imported.
func (l *Ledger) UseDB(db *store.DB) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.db = db
	if db == nil {
		return
	}
	if stored := db.Requests(); len(stored) > 0 {
		l.records = make([]Record, 0, len(stored))
		for _, r := range stored {
			l.records = append(l.records, Record{
				At: r.At, KeyID: r.KeyID, CardID: r.CardID, Provider: r.Provider,
				Model: r.Model, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
				CacheRead: r.CacheRead, CacheCreate: r.CacheWrite, Status: r.Status,
				Streamed: r.Streamed, TraceID: r.TraceID, Estimated: r.Estimated,
				CostMicros: r.CostMicros, Priced: r.Priced,
			})
		}
	}
}

// Close releases the append handle.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// Append writes one record and indexes it. It is the only writer.
func (l *Ledger) Append(r Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.appendLocked(r)
}

func (l *Ledger) appendLocked(r Record) error {
	if r.At.IsZero() {
		r.At = time.Now()
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if l.file != nil {
		if _, err := l.file.Write(line); err != nil {
			return err
		}
		// Cheap durability for a ledger that is the only record of spend.
		_ = l.file.Sync()
	}
	if l.db != nil {
		if err := l.db.AppendRequest(store.Request{
			At: r.At, KeyID: r.KeyID, CardID: r.CardID, Provider: r.Provider,
			Session: r.Session, Model: r.Model, InputTokens: r.InputTokens,
			OutputTokens: r.OutputTokens,
			CacheRead:    r.CacheRead, CacheWrite: r.CacheCreate, Status: r.Status,
			Streamed: r.Streamed, TraceID: r.TraceID, Estimated: r.Estimated,
			CostMicros: r.CostMicros, Priced: r.Priced,
		}); err != nil {
			return err
		}
	}
	l.records = append(l.records, r)
	return nil
}

// Reservation is the claim one in-flight request holds against each applicable limit.
//
// Release is idempotent and must be called on every path, including early returns: a
// reservation that is never released makes the key look permanently spent, which is worse
// than a wrong number because it stops the user's work.
type Reservation struct {
	ledger   *Ledger
	limitIDs []string
	estimate int64
	once     sync.Once
}

// Release drops the reservation and records what the request actually used. settled is the
// real token count; it may be zero on an early return, in which case only the reservation
// is dropped.
func (r *Reservation) Release(rec Record) {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.ledger.mu.Lock()
		defer r.ledger.mu.Unlock()
		for _, id := range r.limitIDs {
			r.ledger.reserved[id] -= r.estimate
			if r.ledger.reserved[id] < 0 {
				r.ledger.reserved[id] = 0
			}
		}
		// A request that never reached the provider is not usage and does not belong in
		// the ledger; the caller signals that by leaving the model empty.
		if rec.Model != "" {
			_ = r.ledger.appendLocked(rec)
		}
	})
}

// Estimate is the token bound a request reserves before it starts: a quarter of the body
// size (a cheap upper bound on prompt tokens) plus this key's mean output in the window, so
// a burst of parallel calls reserves something proportional to what they will cost.
func (l *Ledger) Estimate(keyID string, bodyBytes int) int64 {
	l.mu.Lock()
	mean := l.meanOutputLocked(keyID)
	l.mu.Unlock()

	est := int64(bodyBytes/4) + mean
	if est < 1 {
		est = 1
	}
	return est
}

func (l *Ledger) meanOutputLocked(keyID string) int64 {
	var sum int64
	var n int64
	// Mean over the last 24h: long enough to be stable, short enough to follow a change in
	// how the user uses the key.
	cutoff := time.Now().Add(-24 * time.Hour)
	for i := len(l.records) - 1; i >= 0; i-- {
		r := l.records[i]
		if r.At.Before(cutoff) {
			break
		}
		if keyID != "" && r.KeyID != keyID {
			continue
		}
		sum += r.OutputTokens
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / n
}

// Admit reports whether one more request may start against every limit that applies to it,
// and returns the reservation to release when it finishes.
//
// The adapter shape is deliberately the same as the spec's sketch: check every applicable
// limit, then reserve once across all of them.
func (l *Ledger) Admit(lims []settings.Limit, keyID, provider, model string, estimate int64) (*Reservation, bool) {
	if keyID == "" || len(lims) == 0 {
		// Nothing to enforce: a request with no provider key is unmetered, which is how the
		// app talks to itself.
		return &Reservation{ledger: l}, true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	applicable := make([]settings.Limit, 0, len(lims))
	for _, lim := range lims {
		if lim.KeyID != "" && lim.KeyID != keyID {
			continue
		}
		if !ModelAllowed(lim, provider, model) {
			continue
		}
		applicable = append(applicable, lim)
	}
	if len(applicable) == 0 {
		return &Reservation{ledger: l}, true
	}

	for _, lim := range applicable {
		used := l.tokensInLocked(lim, now)
		if used+l.reserved[lim.ID]+estimate > lim.CapTokens {
			return &Reservation{ledger: l}, false
		}
	}

	ids := make([]string, 0, len(applicable))
	for _, lim := range applicable {
		ids = append(ids, lim.ID)
		l.reserved[lim.ID] += estimate
	}
	return &Reservation{ledger: l, limitIDs: ids, estimate: estimate}, true
}

// ModelAllowed applies a limit's optional model scope: "<provider>/<model>" matches one
// model, "<provider>/*" matches every model from a provider, and no scope matches anything.
func ModelAllowed(lim settings.Limit, provider, model string) bool {
	if len(lim.Models) == 0 {
		return true
	}
	full := provider + "/" + model
	for _, pattern := range lim.Models {
		if pattern == full {
			return true
		}
		if len(pattern) > 0 && pattern[len(pattern)-1] == '*' {
			prefix := pattern[:len(pattern)-1] // keeps the "/" before the wildcard
			if len(full) >= len(prefix) && full[:len(prefix)] == prefix {
				return true
			}
		}
	}
	return false
}

// WindowStart is where the current window began.
//
// A cycle of N seconds counts from when the limit was set, so "a week" means a week from
// setup and then every week after, not a rolling seven days that never resets. A window of
// zero means a calendar month in local time, which is what a monthly subscription means.
func WindowStart(lim settings.Limit, now time.Time) time.Time {
	if lim.WindowSec <= 0 {
		y, m, _ := now.Date()
		return time.Date(y, m, 1, 0, 0, 0, 0, now.Location())
	}
	d := time.Duration(lim.WindowSec) * time.Second
	if lim.SetAt.IsZero() || now.Before(lim.SetAt) {
		return now.Add(-d)
	}
	return lim.SetAt.Add((now.Sub(lim.SetAt) / d) * d)
}

func (l *Ledger) tokensInLocked(lim settings.Limit, now time.Time) int64 {
	start := WindowStart(lim, now)
	var sum int64
	for i := len(l.records) - 1; i >= 0; i-- {
		r := l.records[i]
		if r.At.Before(start) {
			break // records are append-ordered, so this ends the scan
		}
		if lim.KeyID != "" && r.KeyID != lim.KeyID {
			continue
		}
		if !ModelAllowed(lim, r.Provider, r.Model) {
			continue
		}
		sum += r.Tokens()
	}
	return sum
}

// Usage is one limit's current standing, for the tray.
type Usage struct {
	Limit      settings.Limit
	Used       int64
	Reserved   int64
	WindowFrom time.Time
	ResetsAt   time.Time
}

// Fill computes the current standing of every limit.
func (l *Ledger) Usage(lims []settings.Limit) []Usage {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	out := make([]Usage, 0, len(lims))
	for _, lim := range lims {
		from := WindowStart(lim, now)
		resets := from.Add(time.Duration(lim.WindowSec) * time.Second)
		if lim.WindowSec <= 0 {
			y, m, _ := from.Date()
			resets = time.Date(y, m+1, 1, 0, 0, 0, 0, now.Location())
		}
		out = append(out, Usage{
			Limit:      lim,
			Used:       l.tokensInLocked(lim, now),
			Reserved:   l.reserved[lim.ID],
			WindowFrom: from,
			ResetsAt:   resets,
		})
	}
	return out
}

// Recent returns the newest n records, newest first.
func (l *Ledger) Recent(n int) []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.records) {
		n = len(l.records)
	}
	out := make([]Record, 0, n)
	for i := len(l.records) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.records[i])
	}
	return out
}

// Totals is spend grouped by key id since a cutoff, used by the tray's summary line.
func (l *Ledger) Totals(since time.Time) map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int64{}
	for _, r := range l.records {
		if r.At.Before(since) {
			continue
		}
		out[r.KeyID] += r.Tokens()
	}
	return out
}

// Value is the API-equivalent worth of what one provider spent since a cutoff.
//
// It answers the question a flat fee hides: a subscription that costs a fixed amount is good value
// or bad value depending on what its tokens would have cost at published rates. Micros covers the
// requests that had a published price; Unpriced counts the tokens of those that did not, so the
// page can say "worth less than this, and here is how much we could not price" instead of implying
// the unpriced tokens were free.
func (l *Ledger) Value(provider string, since time.Time) (micros int64, priced int, unpricedTokens int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.records {
		if r.At.Before(since) || r.Provider != provider {
			continue
		}
		if r.Priced {
			micros += r.CostMicros
			priced++
			continue
		}
		unpricedTokens += r.InputTokens + r.OutputTokens
	}
	return micros, priced, unpricedTokens
}

// Keys returns the key ids present in the ledger, sorted, for diagnostics.
func (l *Ledger) Keys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]struct{}{}
	for _, r := range l.records {
		seen[r.KeyID] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Path is where this ledger lives.
func (l *Ledger) Path() string { return l.path }

var _ = fmt.Sprintf // keep fmt imported for future error wrapping

// Since returns every record at or after a cutoff, oldest first. The panel reads its
// charts from this: one pass over the ledger beats asking for a total, a series and a list
// separately, and all three would otherwise disagree about the same instant.
func (l *Ledger) Since(t time.Time) []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, 0, 64)
	for _, r := range l.records {
		if !r.At.Before(t) {
			out = append(out, r)
		}
	}
	return out
}
