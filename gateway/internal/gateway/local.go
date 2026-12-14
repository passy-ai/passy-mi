package gateway

// The panel's own reads.
//
// This app is a gateway with a menu bar, not a client of somebody else's API: the numbers
// on screen come from the ledger this process writes and the providers it holds. So the
// gateway answers the three questions the panel asks — what did I spend, what happened
// recently, and what can I call — out of its own state, on loopback, without a credential.
//
// The JSON shapes are the ones the panel already understood when it was reading a hosted
// API. Keeping them means the read side stayed one implementation: a second vocabulary for
// the same numbers would have to be translated at every call site.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/keys"
	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/quota"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// localRoute answers one panel read. It returns false when the path is not a local read,
// so the proxy can have it.
func (s *Server) localRoute(w http.ResponseWriter, r *http.Request) bool {
	// Reads only. A POST to the same path is a write and belongs to localMutation — without
	// this, creating a card answered with the card list and created nothing.
	if r.Method != http.MethodGet {
		return false
	}
	// The route is resolved first and served second, so the key check cannot be forgotten by
	// adding a case: a path this switch knows is a path that authenticated. That matters here
	// more than in the proxy, because a loopback socket is reachable by every process on the
	// machine, and these routes answer with card tokens, spend history and the account behind
	// each subscription.
	var handle func(http.ResponseWriter, *http.Request)
	switch r.URL.Path {
	case "/v1/usage":
		handle = s.usage
	case "/v1/usage/activity":
		handle = s.activity
	case "/v1/usage/series":
		handle = s.series
	case "/v1/usage/limits":
		handle = s.limits
	case "/v1/usage/plan":
		handle = s.plan
	case "/v1/debug/vendor/devin":
		handle = s.devinPayload
	case "/v1/debug/vendor/antigravity":
		handle = s.antigravityPayload
	case "/v1/keys":
		handle = s.keys
	case "/v1/providers/oauth":
		handle = s.subscriptionLogins
	case "/v1/providers":
		handle = s.providers
	case "/v1/catalogue":
		// The panel's Models page asks what this install can route. `/v1/models` is the
		// agent's view and needs a card key, which the panel does not have; this is the
		// same list, unscoped, behind the gateway key.
		handle = func(w http.ResponseWriter, r *http.Request) {
			s.cataloguePanel(w, providersFor(s.cfg.Store.Snapshot(), settings.Card{}))
		}
	case "/v1/traces/export":
		handle = s.traceExport
	case "/v1/traces/sinks":
		handle = s.traceSinks
	case "/v1/traces":
		handle = s.localTraces
	case "/v1/history":
		handle = s.historyExport
	default:
		return false
	}
	if !s.isOperator(r) {
		s.refuseOperator(w)
		return true
	}
	handle(w, r)
	return true
}

// devinPayload is the vendor's own bytes, for the one page that has to map a plan onto a
// model list it did not name.
func (s *Server) devinPayload(w http.ResponseWriter, r *http.Request) {
	raw := quota.DevinPayload()
	if len(raw) == 0 {
		http.Error(w, `{"error":{"message":"no devin payload read yet"}}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// antigravityPayload is the same debug read for the seat whose quota arrives in a shape of its
// own. Read-only, and the reason it exists: a mapping written against a guess is how this page
// came to print nineteen identical rows.
func (s *Server) antigravityPayload(w http.ResponseWriter, r *http.Request) {
	raw := quota.VendorPayload()
	if len(raw) == 0 {
		http.Error(w, `{"error":{"message":"no antigravity payload read yet"}}`, http.StatusNotFound)
		return
	}
	// The quota document and the plan document beside it: one says what is left, the other
	// says which plan, and a row that cannot name its plan needs both to explain itself.
	body := struct {
		Quota json.RawMessage `json:"quota"`
		Plan  json.RawMessage `json:"plan,omitempty"`
	}{Quota: raw, Plan: quota.TiersPayload()}
	encoded, err := json.Marshal(body)
	if err != nil {
		http.Error(w, `{"error":{"message":"payload"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encoded)
}

// cutoff turns the panel's range into an instant pair.
//
// A range is either a preset ("7d"), which the chips use, or an explicit `from`/`to`
// pair, which the calendar sends. Both end up here so the three read endpoints cannot
// disagree about what "now" means within one render. An unknown range is a day, which is
// the chip the panel opens on — guessing wide would make a typo look like a month of spend.
func cutoff(r *http.Request) (string, time.Time, time.Time) {
	if from, to, ok := explicitRange(r); ok {
		return "custom", from, to
	}
	rangeKey := r.URL.Query().Get("range")
	now := time.Now()
	switch rangeKey {
	case "today":
		return rangeKey, startOfDay(now), time.Time{}
	case "month":
		return rangeKey, startOfMonth(now), time.Time{}
	case "6m":
		return rangeKey, now.AddDate(0, -6, 0), time.Time{}
	case "all":
		// The ledger is bounded by its own first record; epoch is simply "everything".
		return rangeKey, time.Unix(0, 0), time.Time{}
	}
	days := 1
	switch rangeKey {
	case "3d":
		days = 3
	case "7d":
		days = 7
	case "15d":
		days = 15
	case "30d":
		days = 30
	case "1d", "":
		days = 1
		rangeKey = "1d"
	default:
		rangeKey = "1d"
	}
	return rangeKey, time.Now().Add(-time.Duration(days) * 24 * time.Hour), time.Time{}
}

// explicitRange reads `from`/`to` (either a date or a full instant) and returns the
// half-open [from, to) span the calendar drew. A day-only `to` covers that whole day
// inclusive, which is what a person selecting "13" means.
func explicitRange(r *http.Request) (time.Time, time.Time, bool) {
	rawFrom := r.URL.Query().Get("from")
	rawTo := r.URL.Query().Get("to")
	if rawFrom == "" || rawTo == "" {
		return time.Time{}, time.Time{}, false
	}
	from, okFrom := parseInstant(rawFrom)
	to, okTo := parseInstant(rawTo)
	if !okFrom || !okTo || !to.After(from) {
		return time.Time{}, time.Time{}, false
	}
	return from, to, true
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func startOfMonth(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
}

func parseInstant(raw string) (time.Time, bool) {
	for _, layout := range []string{
		time.RFC3339, "2006-01-02T15:04:05", "2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			if layout == "2006-01-02" {
				return t, true
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// inWindow applies the upper bound of an explicit range. Presets have none: "last 7
// days" ends now, and ledger records cannot be in the future.
func inWindow(records []limits.Record, until time.Time) []limits.Record {
	if until.IsZero() {
		return records
	}
	out := make([]limits.Record, 0, len(records))
	for _, rec := range records {
		if rec.At.Before(until) {
			out = append(out, rec)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// microsToUSD is the ledger's millionth-of-a-dollar unit as the dollars every page prints.
func microsToUSD(micros int64) float64 {
	return float64(micros) / 1e6
}

// modelLabel names a record the way the panel groups it: provider/model, which is also
// what an agent has to ask for when it wants one provider's model specifically.
func modelLabel(rec limits.Record) string {
	if rec.Provider == "" {
		return rec.Model
	}
	return rec.Provider + "/" + rec.Model
}

type usageModel struct {
	Model      string  `json:"model"`
	Tokens     int64   `json:"tokens"`
	Input      int64   `json:"input"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Output     int64   `json:"output"`
	Requests   int64   `json:"requests"`
	Cost       float64 `json:"cost"`
	SharePct   float64 `json:"share_pct"`
}

// usageKey is the ledger at the grain the panel's spend ring divides: one row per
// credential, card and model. The alternative was summing the newest rows on the panel, which
// made an all-time ring describe whatever the last forty requests happened to be.
type usageKey struct {
	KeyID      string  `json:"key_id"`
	CardID     string  `json:"card_id"`
	Provider   string  `json:"provider"`
	Model      string  `json:"model"`
	Tokens     int64   `json:"tokens"`
	Input      int64   `json:"input"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Output     int64   `json:"output"`
	Requests   int64   `json:"requests"`
	Cost       float64 `json:"cost"`
	SharePct   float64 `json:"share_pct"`
	// Days is the same figures split by day, so a page can draw a window of the ledger from
	// one complete read instead of filtering a sample of its newest rows.
	Days []usageKeyDay `json:"days"`
	// dayIndex is where a day's row lives in Days, so the pass stays one loop.
	dayIndex map[string]int
}

type usageKeyDay struct {
	Day      string  `json:"day"`
	Tokens   int64   `json:"tokens"`
	Requests int64   `json:"requests"`
	Cost     float64 `json:"cost"`
}

type usageDay struct {
	Day      string  `json:"day"`
	Tokens   int64   `json:"tokens"`
	Requests int64   `json:"requests"`
	Cost     float64 `json:"cost"`
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	rangeKey, since, until := cutoff(r)
	records := inWindow(s.cfg.Ledger.Since(since), until)

	var in, out, requests int64
	var pricedMicros, unpricedTokens int64
	byModel := map[string]*usageModel{}
	byKey := map[string]*usageKey{}
	byDay := map[string]*usageDay{}

	for _, rec := range records {
		tokens := rec.Tokens()
		in += rec.InputTokens
		out += rec.OutputTokens
		requests++
		// A subscription is not a free request: its tokens are worth what the same call would
		// cost at published rates. The ledger priced it when it happened, and a record the
		// catalogue could not price is counted in tokens instead of money, never as $0.00.
		if rec.Priced {
			pricedMicros += rec.CostMicros
		} else {
			unpricedTokens += rec.InputTokens + rec.OutputTokens
		}

		key := rec.KeyID + "\x00" + rec.CardID + "\x00" + rec.Provider + "\x00" + rec.Model
		tally := byKey[key]
		if tally == nil {
			tally = &usageKey{
				KeyID: rec.KeyID, CardID: rec.CardID, Provider: rec.Provider, Model: rec.Model,
				dayIndex: map[string]int{},
			}
			byKey[key] = tally
		}
		tally.Tokens += tokens
		tally.Input += rec.InputTokens
		tally.CacheRead += rec.CacheRead
		tally.CacheWrite += rec.CacheCreate
		tally.Output += rec.OutputTokens
		tally.Requests++
		if rec.Priced {
			tally.Cost += microsToUSD(rec.CostMicros)
		}
		dayKey := rec.At.Local().Format("2006-01-02")
		// Two-value lookup: a missing day returns 0, and 0 is a real index.
		if idx, ok := tally.dayIndex[dayKey]; ok {
			tally.Days[idx].Tokens += tokens
			tally.Days[idx].Requests++
			if rec.Priced {
				tally.Days[idx].Cost += microsToUSD(rec.CostMicros)
			}
		} else {
			tally.dayIndex[dayKey] = len(tally.Days)
			split := usageKeyDay{Day: dayKey, Tokens: tokens, Requests: 1}
			if rec.Priced {
				split.Cost = microsToUSD(rec.CostMicros)
			}
			tally.Days = append(tally.Days, split)
		}

		label := modelLabel(rec)
		entry := byModel[label]
		if entry == nil {
			entry = &usageModel{Model: label}
			byModel[label] = entry
		}
		entry.Tokens += tokens
		entry.Input += rec.InputTokens
		entry.CacheRead += rec.CacheRead
		entry.CacheWrite += rec.CacheCreate
		entry.Output += rec.OutputTokens
		entry.Requests++
		if rec.Priced {
			entry.Cost += microsToUSD(rec.CostMicros)
		}

		day := byDay[dayKey]
		if day == nil {
			day = &usageDay{Day: dayKey}
			byDay[dayKey] = day
		}
		day.Tokens += tokens
		day.Requests++
		if rec.Priced {
			day.Cost += microsToUSD(rec.CostMicros)
		}
	}

	total := in + out
	models := make([]usageModel, 0, len(byModel))
	for _, entry := range byModel {
		if total > 0 {
			entry.SharePct = math.Round(float64(entry.Tokens)/float64(total)*1000) / 10
		}
		models = append(models, *entry)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].Tokens > models[j].Tokens })

	keys := make([]usageKey, 0, len(byKey))
	for _, entry := range byKey {
		if total > 0 {
			entry.SharePct = math.Round(float64(entry.Tokens)/float64(total)*1000) / 10
		}
		keys = append(keys, *entry)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Tokens == keys[j].Tokens {
			return keys[i].Model < keys[j].Model
		}
		return keys[i].Tokens > keys[j].Tokens
	})

	days := make([]usageDay, 0, len(byDay))
	for _, day := range byDay {
		days = append(days, *day)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Day < days[j].Day })

	payload := map[string]any{
		"range": rangeKey,
		"since": since.UTC().Format(time.RFC3339),
		"summary": map[string]any{
			"input_tokens":    in,
			"output_tokens":   out,
			"total_tokens":    total,
			"requests":        requests,
			"cost":            microsToUSD(pricedMicros),
			"list_cost":       microsToUSD(pricedMicros),
			"unpriced_tokens": unpricedTokens,
		},
		"by_model": models,
		"by_key":   keys,
		"by_day":   days,
	}
	if !until.IsZero() {
		payload["until"] = until.UTC().Format(time.RFC3339)
	}
	writeJSON(w, payload)
}

// activityLimit is the most rows one read returns. It is a page size, not a sampling
// strategy: above it the answer says how many rows the range holds.
const activityLimit = 5000

func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	_, since, until := cutoff(r)
	limit := 40
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= activityLimit {
			limit = n
		}
	}

	records := inWindow(s.cfg.Ledger.Since(since), until)
	rows := make([]map[string]any, 0, limit)
	for i := len(records) - 1; i >= 0 && len(rows) < limit; i-- {
		rec := records[i]
		id := rec.TraceID
		if id == "" {
			id = strconv.FormatInt(rec.At.UnixNano(), 36)
		}
		row := map[string]any{
			"id":            id,
			"created_at":    rec.At.UTC().Format(time.RFC3339Nano),
			"model":         modelLabel(rec),
			"input_tokens":  rec.InputTokens,
			"output_tokens": rec.OutputTokens,
			"total_tokens":  rec.Tokens(),
			"cost":          microsToUSD(rec.CostMicros),
			"priced":        rec.Priced,
			"type":          "standard",
			"is_spillover":  false,
		}
		// Cache tokens are real spend, and they are in the ledger whether or not a span
		// exists. Without them the panel drew zero cache on a provider that billed for it.
		if rec.CacheRead != 0 {
			row["cache_read_tokens"] = rec.CacheRead
		}
		if rec.CacheCreate != 0 {
			row["cache_write_tokens"] = rec.CacheCreate
		}
		// The session is the agent's own id for the run, and it rides the row that already
		// carries the agent: a caller reading "which run was this" needs both from one read.
		if rec.Session != "" {
			row["session"] = rec.Session
		}
		if rec.KeyID != "" {
			// Which credential spent this. The ledger has always written it; the row did
			// not carry it, so the panel could not say which custom endpoint answered and
			// printed every one of them as "Custom provider".
			row["key_id"] = rec.KeyID
		}
		if rec.TraceID != "" {
			// The panel turns this into a link into the collector, and it is the same id
			// the exporter wrote, so pasting it into the trace UI lands on the span.
			row["trace_id"] = rec.TraceID
		}
		rows = append(rows, row)
	}
	// `total` is what the range holds, so a page showing the newest rows can say so instead of
	// presenting a sample as the whole ledger.
	writeJSON(w, map[string]any{
		"data":      rows,
		"total":     len(records),
		"truncated": len(records) > len(rows),
	})
}

func (s *Server) series(w http.ResponseWriter, r *http.Request) {
	rangeKey, since, until := cutoff(r)
	now := time.Now()
	if until.IsZero() {
		until = now
	}
	records := inWindow(s.cfg.Ledger.Since(since), until)

	// The chart draws one bar per bucket, so the bucket width is what decides whether
	// the chart reads as a timeline or as a row of slabs: a day-wide bucket over a
	// one-day window is a single bar filling the panel. Step by the window instead,
	// aiming for the ~24-30 columns a chart is read at, and the density stays constant
	// whether the window is today or six months.
	step, layout := seriesStep(until.Sub(since))
	align := func(t time.Time) time.Time { return t.Local().Truncate(step) }

	// "All time" starts at the epoch; the axis should start at the first record rather
	// than at 1970, or the window would be hundreds of empty buckets wide.
	start := align(since)
	if first := firstRecordAt(records); !first.IsZero() {
		if first.Truncate(step).Before(start) || since.Unix() <= 0 {
			start = align(first)
		}
	}
	// A window that has not closed yet still gets its current bucket.
	end := align(until)
	if !end.After(until) {
		end = end.Add(step)
	}
	// A bounded number of columns: a corrupt ledger timestamp must not ask the panel to
	// draw a million bars.
	const maxBuckets = 400
	if count := int(end.Sub(start)/step) + 1; count > maxBuckets {
		start = end.Add(-time.Duration(maxBuckets-1) * step)
	}

	type bucket struct {
		Start      string
		Tokens     int64
		Requests   int64
		CostMicros int64
		Segments   map[string]int64
		// Hits counts requests per segment. It is separate from Segments because a request
		// can carry tokens — or cost one and carry none — and the panel draws the two
		// numbers differently.
		Hits map[string]int64
		// Costs is what each segment's tokens were worth, in micro-dollars. A histogram bar
		// and its hover card read the same number the ledger recorded.
		Costs map[string]int64
	}
	order := make([]string, 0, 32)
	byKey := make(map[string]*bucket, 32)
	for at := start; at.Before(end) || at.Equal(end); at = at.Add(step) {
		key := at.Format("2006-01-02T15:04")
		if _, ok := byKey[key]; ok {
			continue
		}
		order = append(order, key)
		byKey[key] = &bucket{
			Start:    at.UTC().Format(time.RFC3339),
			Segments: map[string]int64{},
			Hits:     map[string]int64{},
			Costs:    map[string]int64{},
		}
	}
	models := map[string]bool{}
	for _, rec := range records {
		key := align(rec.At).Format("2006-01-02T15:04")
		b := byKey[key]
		if b == nil {
			// A record outside the grid (clock skew, a range built by hand) is dropped
			// rather than drawn at the edge, where it would put traffic in the wrong hour.
			continue
		}
		b.Tokens += rec.Tokens()
		b.Requests++
		label := modelLabel(rec)
		b.Segments[label] += rec.Tokens()
		b.Hits[label]++
		if rec.Priced {
			b.Costs[label] += rec.CostMicros
			b.CostMicros += rec.CostMicros
		}
		models[label] = true
	}

	modelNames := make([]string, 0, len(models))
	for name := range models {
		modelNames = append(modelNames, name)
	}
	sort.Strings(modelNames)

	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		b := byKey[key]
		segments := make([]map[string]any, 0, len(b.Segments))
		for _, name := range modelNames {
			if tokens, ok := b.Segments[name]; ok {
				segments = append(segments, map[string]any{
					"model": name, "tokens": tokens, "requests": b.Hits[name],
					"cost": microsToUSD(b.Costs[name]),
				})
			}
		}
		label := key
		if at, err := time.ParseInLocation("2006-01-02T15:04", key, time.Local); err == nil {
			label = at.Format(layout)
		}
		out = append(out, map[string]any{
			"start": b.Start, "label": label, "tokens": b.Tokens,
			"requests": b.Requests, "cost": microsToUSD(b.CostMicros), "segments": segments,
		})
	}

	writeJSON(w, map[string]any{
		"range":   rangeKey,
		"bucket":  bucketName(step),
		"models":  modelNames,
		"buckets": out,
	})
}

// seriesStep picks the bucket width for a window. The list is deliberately short: a
// chart that changes its unit at odd intervals is harder to read than one that moves
// between hours, half-days and days.
func seriesStep(window time.Duration) (time.Duration, string) {
	if window <= 0 {
		window = 24 * time.Hour
	}
	steps := []time.Duration{
		time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
		24 * time.Hour, 7 * 24 * time.Hour,
	}
	step := steps[len(steps)-1]
	for _, candidate := range steps {
		if window/candidate <= 32 {
			step = candidate
			break
		}
	}
	switch {
	case step < time.Hour:
		return step, "15:04"
	case step < 24*time.Hour && window > 26*time.Hour:
		// Across days an hour alone repeats: "14:00" would appear on the axis several
		// times and stop anchoring anything.
		return step, "Jan 2 15:04"
	case step < 24*time.Hour:
		return step, "15:04"
	default:
		return step, "Jan 2"
	}
}

func bucketName(step time.Duration) string {
	switch {
	case step < 24*time.Hour:
		return "hour"
	case step < 7*24*time.Hour:
		return "day"
	default:
		return "week"
	}
}

func firstRecordAt(records []limits.Record) time.Time {
	if len(records) == 0 {
		return time.Time{}
	}
	return records[0].At
}

// limits reports each provider's cap per window. The windows are the four the panel draws;
// a provider with no cap in a window simply has no cap_tokens for it.
func (s *Server) limits(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot()
	rangeKey, _, _ := cutoff(r)

	windows := []map[string]any{
		{"key": "5h", "label": "5h", "seconds": 18000},
		{"key": "1d", "label": "day", "seconds": 86400},
		{"key": "7d", "label": "week", "seconds": 604800},
		{"key": "30d", "label": "month", "seconds": 2592000},
	}

	perProvider := make([]map[string]any, 0, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		rows := make([]map[string]any, 0, len(windows))
		for _, window := range windows {
			seconds := window["seconds"].(int)
			now := time.Now()
			from := now.Add(-time.Duration(seconds) * time.Second)
			var used, requests int64
			for _, rec := range s.cfg.Ledger.Since(from) {
				if rec.KeyID != provider.KeyID {
					continue
				}
				used += rec.Tokens()
				requests++
			}
			var capTokens any
			for _, limit := range cfg.Limits {
				if limit.KeyID == provider.KeyID && limit.WindowSec == int64(seconds) {
					capTokens = limit.CapTokens
				}
			}
			rows = append(rows, map[string]any{
				"key":         window["key"],
				"used_tokens": used,
				"used_cost":   0,
				"requests":    requests,
				"cap_tokens":  capTokens,
			})
		}
		perProvider = append(perProvider, map[string]any{
			"provider":   provider.Name,
			"cap_amount": nil,
			"cap_window": nil,
			"per_token":  0,
			"windows":    rows,
		})
	}

	writeJSON(w, map[string]any{
		"range":     rangeKey,
		"windows":   windows,
		"providers": perProvider,
	})
}

// keys lists the cards. "Card" is the product word; "key" is the shape the panel's list
// already renders (a name, a masked token, per-key usage) — one row, two names.
func (s *Server) keys(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot()
	now := time.Now()
	from := now.Add(-30 * 24 * time.Hour)

	rows := make([]map[string]any, 0, len(cfg.Cards))
	for i, card := range cfg.Cards {
		var tokens, requests, micros int64
		var lastUsed time.Time
		for _, rec := range s.cfg.Ledger.Since(from) {
			if rec.CardID != card.ID {
				continue
			}
			tokens += rec.Tokens()
			micros += rec.CostMicros
			requests++
			if rec.At.After(lastUsed) {
				lastUsed = rec.At
			}
		}
		status := "active"
		if card.Archived {
			status = "archived"
		}
		row := map[string]any{
			"id":          card.ID,
			"name":        card.Name,
			"archived":    card.Archived,
			"status":      status,
			"created_at":  card.CreatedAt.UTC().Format(time.RFC3339),
			"usage_limit": nil,
			"spent":       microsToUSD(micros),
			"is_self":     i == 0,
			"is_child":    i > 0,
			"is_trial":    false,
			"tokens":      tokens,
			"cost":        microsToUSD(micros),
			"requests":    requests,
		}
		if !lastUsed.IsZero() {
			row["last_used_at"] = lastUsed.UTC().Format(time.RFC3339)
		}
		rows = append(rows, row)
	}
	writeJSON(w, map[string]any{"data": rows})
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Store.Snapshot()
	rows := make([]map[string]any, 0, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		// The tail is read off the secret, not off the record. A stored tail goes stale the
		// moment the key is replaced, and it was saved from whatever was in the field: demo's
		// key had been replaced with a real one and its row still printed the last four
		// characters of the address first saved there, `1/v1`, as if that were the key.
		tail := ""
		// Only a key is in the Keychain. A subscription's credential is a file, and asking
		// the Keychain for an account that was never stored there blocks the whole list on a
		// query waiting for an answer that will not come: the panel's list then spins instead
		// of drawing the connection that is working.
		// Whether this connection can authenticate at all. A key that was stored somewhere
		// this gateway cannot read — the Keychain of an older build, a file a cleanup took —
		// used to be indistinguishable from a working connection: it listed itself as
		// connected and failed the first request. The panel needs the difference to be able
		// to say it.
		keyState := "ok"
		// The plan a subscription belongs to, and the account it is signed in as, read from
		// the stored credential. Not a secret — a plan name and an address are what the row
		// prints to tell two connections apart — and not available from anywhere else: the
		// document keeps only the account, so without this a panel can say "Claude Code" but
		// not which plan, and the Models page falls back to the connection's label.
		plan := ""
		bundleAccount := ""
		if provider.Auth != "oauth" {
			secret, err := s.cfg.Keys.Get(provider.KeyID)
			if err != nil {
				keyState = "missing"
			}
			// A stored value that is an address is not a key. The two boxes of the custom form
			// are one tab apart and both take a paste, and a URL in the key field saved as a
			// connection that looked healthy and answered nothing: the row printed the tail of
			// an address, `1/v1`, as if it were the last four characters of a credential.
			if err == nil && looksLikeAddress(secret) {
				// No tail either: four characters of an address are not the last four of a
				// key, and the row printed `••••1/v1` as if they were.
				keyState = "invalid"
			} else if err == nil {
				tail = lastN(secret, 4)
			}
		} else if bundle, err := s.readSubscription(provider.KeyID); err != nil || bundle == "" {
			keyState = "missing"
		} else {
			var stored struct {
				Plan    string `json:"plan"`
				Account string `json:"account"`
			}
			if json.Unmarshal([]byte(bundle), &stored) == nil {
				plan = stored.Plan
				bundleAccount = stored.Account
			}
		}
		// A stored credential the vendor refuses is not an "ok" key, and saying so here is
		// the difference between a page that explains an empty model list and one that
		// reports the connection as fine while nothing it routes can answer.
		if keyState == "ok" && s.cat.refusedKey(provider.Name) {
			keyState = "refused"
		}
		// Enabled is a property of the connection, not of a single "active" slot: a person
		// with two subscriptions has both of them on.
		status := "active"
		if provider.Disabled {
			status = "disabled"
		}
		kind := "byok"
		if provider.Auth == "oauth" {
			kind = "subscription"
		}
		account := provider.Account
		if account == "" {
			account = bundleAccount
		}
		if account == "" {
			account = s.accountOf(r.Context(), provider)
		}
		// A bundle written before the CLI's account file was read has no plan in it, so the
		// row fell back to whatever the catalogue guessed. The CLI's own credential knows the
		// tier, and reading it here is a local file read -- the same one the probe already
		// does -- rather than a network call.
		if plan == "" && provider.Auth == "oauth" && provider.Login != "" {
			if live, ok := cliCredentialByLogin(provider.Login); ok {
				plan = live.Plan
			}
		}
		// The flag is the answer to "can this plan answer", so it is asked rather than
		// assumed: a stored login can outlive the provider's revocation by hours, which is
		// how a row read green while every request came back 401.
		needsLogin := provider.NeedsLogin
		if !needsLogin && provider.Auth == "oauth" && provider.Login != "" {
			if !s.subscriptionAlive(provider) {
				needsLogin = true
				s.noteNeedsLogin(provider.ID, true)
			}
		}
		rows = append(rows, map[string]any{
			"id": provider.ID,
			// The slug, not the display name: the panel groups connections by the catalogue
			// row they belong to, and a name the user typed ("OpenAI 2") is not a key that
			// any list can be matched against.
			"provider":      provider.Kind,
			"name":          provider.Name,
			"status":        status,
			"kind":          kind,
			"base_url":      provider.BaseURL,
			"limit_type":    "tokens",
			"limit_amount":  nil,
			"current_usage": 0,
			"models":        0,
			"created_at":    time.Now().UTC().Format(time.RFC3339),
			"hint":          strings.ToUpper(provider.Fingerprint),
			"tail":          tail,
			"key_id":        provider.KeyID,
			"auth":          provider.Auth,
			"key_state":     keyState,
			"account":       account,
			"plan":          plan,
			"login":         provider.Login,
			"expires":       provider.Expires,
			"needs_login":   provider.NeedsLogin,
			"nick":          prefixOf(provider),
			"no_prefix":     provider.NoPrefix,
		})
	}
	writeJSON(w, map[string]any{"data": rows})
}

// MARK: - Writes

// localMutation answers the panel's writes: creating a card, adding a provider key,
// enabling one, removing one, and pointing a card's traces somewhere.
//
// These are the only routes in this server that change the document, and they exist
// because the panel is the whole UI: there is no second app to configure the gateway with.
func (s *Server) localMutation(w http.ResponseWriter, r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	// Resolved first, authorised second, for the same reason localRoute does it that way: on
	// loopback, an unauthenticated write is a stranger creating cards on this machine and
	// pointing the trace export somewhere.
	var handle func(http.ResponseWriter, *http.Request)
	// The collector endpoint an agent's own OTLP exporter already speaks is the one mutation
	// that is not the panel's: it is authenticated by a card, or by the gateway key a person's
	// own script may carry, and by nothing else.
	agentIngest := false
	switch {
	case path == "/v1/keys" && r.Method == http.MethodPost:
		handle = s.createCard
	case strings.HasPrefix(path, "/v1/keys/") && strings.HasSuffix(path, "/enable"),
		strings.HasPrefix(path, "/v1/keys/") && strings.HasSuffix(path, "/disable"):
		active := strings.HasSuffix(path, "/enable")
		handle = func(w http.ResponseWriter, r *http.Request) { s.setCardStatus(w, r, active) }
	case strings.HasPrefix(path, "/v1/keys/") && strings.HasSuffix(path, "/archive"),
		strings.HasPrefix(path, "/v1/keys/") && strings.HasSuffix(path, "/restore"):
		restore := strings.HasSuffix(path, "/restore")
		handle = func(w http.ResponseWriter, r *http.Request) { s.setCardArchived(w, r, restore) }
	case strings.HasPrefix(path, "/v1/models/provider/") &&
		(strings.HasSuffix(path, "/enable") || strings.HasSuffix(path, "/disable")):
		name := strings.TrimPrefix(path, "/v1/models/provider/")
		handle = func(w http.ResponseWriter, r *http.Request) { s.setModelAccess(w, name) }
	case strings.HasPrefix(path, "/v1/models/") &&
		(strings.HasSuffix(path, "/enable") || strings.HasSuffix(path, "/disable")):
		name := strings.TrimPrefix(path, "/v1/models/")
		handle = func(w http.ResponseWriter, r *http.Request) { s.setModelAccess(w, name) }
	case path == "/v1/providers" && r.Method == http.MethodPost:
		handle = s.createProvider
	case strings.HasPrefix(path, "/v1/providers/") && r.Method == http.MethodPut &&
		!strings.Contains(strings.TrimPrefix(path, "/v1/providers/"), "/"):
		// One connection, edited in place: the address it talks to. Its key has its own
		// route, because a key is a secret and an address is not.
		handle = s.updateProvider
	case strings.HasPrefix(path, "/v1/providers/") && strings.HasSuffix(path, "/enable"),
		strings.HasPrefix(path, "/v1/providers/") && strings.HasSuffix(path, "/disable"):
		active := strings.HasSuffix(path, "/enable")
		handle = func(w http.ResponseWriter, r *http.Request) { s.setProviderActive(w, r, active) }
	case path == "/v1/providers/oauth/setup" && r.Method == http.MethodPost:
		handle = s.setupToken
	case path == "/v1/providers/oauth" && r.Method == http.MethodPost:
		handle = s.importSubscription
	case path == "/v1/providers/oauth/login" && r.Method == http.MethodPost:
		handle = s.beginLogin
	case path == "/v1/providers/oauth/device" && r.Method == http.MethodPost:
		handle = s.startDevice
	case path == "/v1/providers/oauth/device/poll" && r.Method == http.MethodPost:
		handle = s.pollDevice
	case path == "/v1/providers/oauth/device" && r.Method == http.MethodDelete:
		handle = s.cancelDevice
	case path == "/v1/providers/oauth/browser" && r.Method == http.MethodPost:
		handle = s.startBrowser
	case path == "/v1/providers/oauth/browser/poll" && r.Method == http.MethodPost:
		handle = s.pollBrowser
	case path == "/v1/providers/oauth/browser/code" && r.Method == http.MethodPost:
		handle = s.submitBrowserCode
	case path == "/v1/providers/oauth/browser" && r.Method == http.MethodDelete:
		handle = s.cancelBrowser
	// The collector endpoint an agent's own OTLP exporter already speaks. It was answered by
	// the proxy before this, so an agent's tracing POST was treated as a model request and
	// forwarded to a provider.
	case path == "/v1/traces" && r.Method == http.MethodPost:
		handle = s.ingestTraces
		agentIngest = true
	case path == "/v1/traces/export" && r.Method == http.MethodPut:
		handle = s.setTraceExport
	case path == "/v1/traces/export" && r.Method == http.MethodDelete:
		handle = s.removeTraceExport
	case path == "/v1/traces/export/test" && r.Method == http.MethodPost:
		handle = s.testTraceExport
	case path == "/v1/traces/sinks" && r.Method == http.MethodPut:
		handle = s.traceSinks
	case strings.HasPrefix(path, "/v1/traces/sinks/") && strings.HasSuffix(path, "/test") && r.Method == http.MethodPost:
		sink := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/traces/sinks/"), "/test")
		handle = func(w http.ResponseWriter, r *http.Request) {
			r.URL.RawQuery = "id=" + sink
			s.testTraceExport(w, r)
		}
	case strings.HasPrefix(path, "/v1/providers/") && strings.HasSuffix(path, "/key") && r.Method == http.MethodPut:
		handle = s.restoreProviderKey
	case strings.HasPrefix(path, "/v1/providers/") && r.Method == http.MethodPatch:
		handle = s.renameProvider
	case strings.HasPrefix(path, "/v1/providers/") && r.Method == http.MethodDelete:
		handle = s.removeProvider
	default:
		return false
	}
	if agentIngest {
		if _, ok := authorized(s.cfg.Store.Snapshot(), r); !ok && !s.isOperator(r) {
			s.refuseOperator(w)
			return true
		}
	} else if !s.isOperator(r) {
		s.refuseOperator(w)
		return true
	}
	handle(w, r)
	return true
}

func (s *Server) createCard(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string   `json:"name"`
		UsageLimit *float64 `json:"usageLimit"`
		Providers  []string `json:"providers"`
		// Sinks names the collectors this card feeds. Empty means every enabled sink, so a
		// key created before traces had collectors still sends them somewhere.
		Sinks []string `json:"sinks"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "card"
	}
	card := settings.Card{
		ID:        settings.NewID(),
		Name:      name,
		Token:     settings.NewCardToken(),
		Providers: body.Providers,
		Sinks:     body.Sinks,
		CreatedAt: time.Now(),
	}
	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		doc.Cards = append(doc.Cards, card)
		return nil
	}); err != nil {
		http.Error(w, `{"error":{"message":"could not save the card"}}`, http.StatusInternalServerError)
		return
	}
	// The token is returned here because this is the only moment the UI can show it; the
	// document keeps it readable (0600) so it can be copied again later.
	writeJSON(w, map[string]any{
		"key": map[string]any{
			"id":          card.ID,
			"name":        card.Name,
			"token":       card.Token,
			"usage_limit": body.UsageLimit,
		},
	})
}

func (s *Server) cardIDFromPath(path string) (string, bool) {
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	// /v1/keys/<id>/<verb>
	if len(parts) < 4 || parts[1] != "v1" || parts[2] != "keys" {
		return "", false
	}
	return parts[3], true
}

func (s *Server) setCardStatus(w http.ResponseWriter, r *http.Request, active bool) {
	id, ok := s.cardIDFromPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// A card is active when it exists; disabling one is removing it. Saying so is better
	// than pretending there is a third state the proxy would have to honour.
	if !active {
		_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
			doc.Cards = filterCards(doc.Cards, id)
			return nil
		})
	}
	writeJSON(w, map[string]any{"id": id, "status": activeOrDisabled(active)})
}

// setCardArchived retires a card, or puts it back. The token is left alone in both
// directions: restoring a card is meant to hand back the key an agent already presents, so
// archiving must not be a rotation with extra steps.
func (s *Server) setCardArchived(w http.ResponseWriter, r *http.Request, restore bool) {
	id, ok := s.cardIDFromPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	found := false
	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Cards {
			if doc.Cards[i].ID != id {
				continue
			}
			doc.Cards[i].Archived = !restore
			found = true
		}
		return nil
	}); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"error": "could not save the card"})
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	status := "archived"
	if restore {
		status = "active"
	}
	writeJSON(w, map[string]any{"id": id, "status": status, "archived": !restore})
}

func filterCards(cards []settings.Card, drop string) []settings.Card {
	out := make([]settings.Card, 0, len(cards))
	for _, card := range cards {
		if card.ID != drop {
			out = append(out, card)
		}
	}
	return out
}

func activeOrDisabled(active bool) string {
	if active {
		return "active"
	}
	return "disabled"
}

// renameProvider gives one connection its own name.
//
// Two connections of the same kind are otherwise identical rows: same logo, same
// "api token", same windows. The name is the only thing that says which subscription is
// which, so it has to be per connection and editable.
// nickTaken reports whether another connection already answers to this handle.
//
// Compared through prefixOf, not against the stored field, because a connection written
// before handles existed has none and still answers to one: the check has to see what the
// router sees.
func (s *Server) nickTaken(nick, exceptID string) bool {
	for _, other := range s.cfg.Store.Snapshot().Providers {
		if other.ID == exceptID {
			continue
		}
		if strings.EqualFold(prefixOf(other), nick) {
			return true
		}
	}
	return false
}

// assignNicks gives every connection the handle its models are addressed by, once.
//
// The prefix used to be computed on the fly from the label, which meant a rename moved the
// address its requests were already using. Writing it down once makes it a thing a person
// owns: they can see it, and change it, and a rename no longer touches it.
//
// Existing connections get the prefix they already answer to, so no config in the wild
// starts failing; the two subscriptions people reach for most get their family name.
func (s *Server) assignNicks() {
	if s.cfg.Store == nil {
		return
	}
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			// A cleared handle is an answer, not a gap: the connection's models keep the
			// ids its vendor gave them, and filling one in here would put the segment back
			// on every restart.
			if doc.Providers[i].Nick != "" || doc.Providers[i].NoPrefix {
				continue
			}
			doc.Providers[i].Nick = cataloguePrefix("", doc.Providers[i].Login, doc.Providers[i].Kind, doc.Providers[i].Name)
		}
		return nil
	})
}

func (s *Server) renameProvider(w http.ResponseWriter, r *http.Request) {
	id := s.providerIDFromPath(r.URL.Path)
	if id == "" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Name string `json:"name"`
		Nick string `json:"nick"`
		// Emptying the handle is a different intent from never having set one: the first
		// wants the vendor's own model ids, the second wants the family's name. Sent
		// explicitly so the two cannot be confused.
		NoPrefix  *bool `json:"noPrefix"`
		NoPrefix2 *bool `json:"no_prefix"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}
	cleared := (body.NoPrefix != nil && *body.NoPrefix) || (body.NoPrefix2 != nil && *body.NoPrefix2)
	name := strings.TrimSpace(body.Name)
	if name == "" {
		http.Error(w, `{"error":{"message":"a name cannot be empty"}}`, http.StatusBadRequest)
		return
	}
	// The name is how an agent addresses this connection and how a person tells it from its
	// neighbour, so the same rule as adding one applies to renaming one.
	if s.nameTaken(name, id) {
		writeError(w, http.StatusConflict, fmt.Sprintf(
			"a connection named %q already exists; pick a different name", name))
		return
	}
	// A handle is typed into agents' configs and appears in every catalogue id, so it has to
	// be a slug nobody else holds: two connections answering to `claude` would make every
	// `claude/...` id ambiguous, and the route would have to guess which one spends.
	nick := strings.TrimSpace(body.Nick)
	if cleared {
		nick = ""
	}
	if nick != "" {
		if slug := aliasOf(nick); slug != nick {
			// A vendor's own name is spelled right and still has no alias, and the shape
			// message used to blame the letters of a word like `openai` that is already all
			// lowercase. Say which rule it broke.
			if reservedAlias(strings.ToLower(nick)) {
				writeError(w, http.StatusBadRequest, fmt.Sprintf(
					"a handle cannot be a vendor name like %q; pick a different one", nick))
				return
			}
			writeError(w, http.StatusBadRequest, fmt.Sprintf(
				"a handle is lowercase letters, digits and single hyphens; %q is not", nick))
			return
		}
		if s.nickTaken(nick, id) {
			writeError(w, http.StatusConflict, fmt.Sprintf(
				"a connection already answers to %q; pick a different handle", nick))
			return
		}
	}
	found := false
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == id {
				doc.Providers[i].Name = name
				switch {
				case nick != "":
					doc.Providers[i].Nick = nick
					doc.Providers[i].NoPrefix = false
				case cleared:
					// The handle is gone and its segment with it: every id on this
					// connection is now the vendor's own spelling.
					doc.Providers[i].Nick = ""
					doc.Providers[i].NoPrefix = true
				}
				found = true
			}
		}
		return nil
	})
	if !found {
		http.NotFound(w, r)
		return
	}
	// The catalogue is built from these addresses, so what it cached is now wrong.
	s.cat.reset()
	writeJSON(w, map[string]any{"data": map[string]any{
		"id": id, "name": name, "nick": nick, "no_prefix": cleared && nick == "",
	}})
}

// restoreProviderKey puts a secret back under an existing connection.
//
// A key used to live in the macOS Keychain, and one written by an older build is invisible
// to this process: the file store reads its own directory, so the connection stayed listed
// with a fingerprint and failed every call with "the key is not readable". Removing and
// re-adding the connection would work and would also drop it from every card. This takes
// the secret for the id that is already there.
func (s *Server) restoreProviderKey(w http.ResponseWriter, r *http.Request) {
	id := s.providerIDFromPath(r.URL.Path)
	if id == "" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(body.Token)
	if token == "" {
		http.Error(w, `{"error":{"message":"that key is empty"}}`, http.StatusBadRequest)
		return
	}
	// An address in the key box is the mistake this form invites: the two fields are a tab
	// apart and both take a paste. Saved, it replaced a working key with something no
	// endpoint can read, and the row printed the last four characters of an address.
	if looksLikeAddress(token) {
		http.Error(w, `{"error":{"message":"that is an address, not a key","type":"invalid_request_error"}}`, http.StatusBadRequest)
		return
	}

	found := false
	account := id
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID != id {
				continue
			}
			found = true
			if doc.Providers[i].KeyID != "" {
				account = doc.Providers[i].KeyID
			}
			doc.Providers[i].Fingerprint = keys.Fingerprint(token)
			// The tail as well: it is what the row prints beside the name, and a replaced
			// key left the last four characters of the one before it on the page.
			doc.Providers[i].Tail = lastN(token, 4)
			return nil
		}
		return nil
	})
	if !found {
		http.NotFound(w, r)
		return
	}
	if s.cfg.Keys == nil {
		http.Error(w, `{"error":{"message":"this gateway has no key store"}}`, http.StatusServiceUnavailable)
		return
	}
	if err := s.cfg.Keys.Set(account, token); err != nil {
		http.Error(w, `{"error":{"message":"the key store refused the key"}}`, http.StatusBadGateway)
		return
	}
	// The catalogue's last word about this connection was about the key it no longer has.
	for _, provider := range s.cfg.Store.Snapshot().Providers {
		if provider.ID == id {
			s.cat.forgetRefusal(provider.Name)
		}
	}
	writeJSON(w, map[string]any{"data": map[string]any{"id": id, "fingerprint": keys.Fingerprint(token)}})
}

// updateProvider changes the address a connection talks to.
//
// A custom endpoint is a URL somebody typed, and until this route existed the only way to
// correct a typo in it was to delete the connection: that took its spend, its cap and its
// place on a card with it. A subscription has no address to edit — its address belongs to the
// login that produced it — so it is refused here rather than silently accepted and ignored.
func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request) {
	id := s.providerIDFromPath(r.URL.Path)
	if id == "" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		BaseURL string `json:"baseUrl"`
		Snake   string `json:"base_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}
	typed := strings.TrimSpace(body.BaseURL)
	if typed == "" {
		typed = strings.TrimSpace(body.Snake)
	}

	cfg := s.cfg.Store.Snapshot()
	var target settings.Provider
	for _, provider := range cfg.Providers {
		if provider.ID == id {
			target = provider
			break
		}
	}
	if target.ID == "" {
		http.NotFound(w, r)
		return
	}
	if target.Auth == "oauth" {
		http.Error(w, `{"error":{"message":"this connection signs in, so its address comes from the login","type":"invalid_request_error"}}`, http.StatusBadRequest)
		return
	}

	base := withScheme(typed)
	if base == "" && !target.LimitsOnly {
		http.Error(w, `{"error":{"message":"that address is empty","type":"invalid_request_error"}}`, http.StatusBadRequest)
		return
	}

	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == id {
				doc.Providers[i].BaseURL = base
				return nil
			}
		}
		return nil
	}); err != nil {
		http.Error(w, `{"error":{"message":"could not save the address"}}`, http.StatusInternalServerError)
		return
	}

	// The catalogue was built against the old address, and what it said about this
	// connection was about that address: both are now stale.
	target.BaseURL = base
	s.cat.forgetRefusal(target.Name)
	s.cat.reset()

	writeJSON(w, map[string]any{"data": map[string]any{
		"id":      id,
		"baseUrl": base,
		"checked": s.probeProvider(target),
	}})
}

func (s *Server) createProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Token    string `json:"token"`
		Name     string `json:"name"`
		Nick     string `json:"nick"`
		BaseURL  string `json:"baseUrl"`
		Kind     string `json:"kind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"could not read the request"}}`, http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(body.Token)
	if token == "" {
		http.Error(w, `{"error":{"message":"that key is empty"}}`, http.StatusBadRequest)
		return
	}

	kind := strings.TrimSpace(body.Kind)
	if kind == "" {
		kind = strings.TrimSpace(body.Provider)
	}
	if looksLikeAddress(token) {
		http.Error(w, `{"error":{"message":"that is an address, not a key","type":"invalid_request_error"}}`, http.StatusBadRequest)
		return
	}
	base := withScheme(strings.TrimSpace(body.BaseURL))
	if base == "" {
		base = defaultBaseURL(kind)
	}
	// A client whose plan is read from a token has no model address, so the empty base URL
	// is the truth about it rather than a field the person forgot.
	limitsOnly := base == "" && limitsOnlyKinds[kind]
	if base == "" && !limitsOnly {
		http.Error(w, `{"error":{"message":"a custom provider needs a base URL"}}`, http.StatusBadRequest)
		return
	}

	// The same credential, pressed twice, is one connection. Two rows for one key meant two
	// limits on the panel for a single card, and a duplicate nobody could tell apart: the
	// fingerprint is the secret itself, and the tail plus base URL catches connections saved
	// before a fingerprint was recorded.
	fingerprint := keys.Fingerprint(token)
	for _, existing := range s.cfg.Store.Snapshot().Providers {
		if existing.Kind != kind {
			continue
		}
		sameSecret := existing.Fingerprint != "" && existing.Fingerprint == fingerprint
		sameNumber := existing.Tail != "" && existing.Tail == lastN(token, 4) &&
			strings.TrimSuffix(existing.BaseURL, "/") == strings.TrimSuffix(base, "/")
		if !sameSecret && !sameNumber {
			continue
		}
		if _, ok := s.replaceKey(existing, token); !ok {
			http.Error(w, `{"error":{"message":"the keychain refused the key"}}`, http.StatusBadGateway)
			return
		}
		// The same question as a create asks: a replaced key is no more verified by being
		// written than a new one is.
		writeJSON(w, map[string]any{"data": map[string]any{
			"id":       existing.ID,
			"provider": existing.Kind,
			"name":     existing.Name,
			"kind":     "byok",
			"masked":   "••••" + lastN(token, 4),
			"replaced": true,
			"checked":  s.probeProvider(existing),
		}})
		return
	}

	name := strings.TrimSpace(body.Name)
	cfg := s.cfg.Store.Snapshot()
	if name == "" {
		name = kind
		// A second connection to the same provider gets its own number rather than a
		// duplicate row nobody can tell apart.
		taken := 1
		for _, existing := range cfg.Providers {
			if strings.HasPrefix(existing.Name, kind) {
				taken++
			}
		}
		if taken > 1 {
			// The counter counts connections by prefix, not names, so it can land on a name
			// somebody chose by hand ("custom 2"). Walk up until the name is free rather than
			// handing the caller a second row it cannot tell from the first.
			name = fmt.Sprintf("%s %d", kind, taken)
			for s.nameTaken(name, "") {
				taken++
				name = fmt.Sprintf("%s %d", kind, taken)
			}
		}
	}

	// The same name at the same address is one connection, and somebody typing it again is
	// replacing that connection's key, not asking for a second row under a name they can
	// already read on this page. Answered here, before anything is written, because the
	// refusal below must not leave a key in the keychain for a provider that was never made.
	for _, existing := range cfg.Providers {
		if !sameEndpoint(existing, name, base, kind) {
			continue
		}
		if _, ok := s.replaceKey(existing, token); !ok {
			http.Error(w, `{"error":{"message":"the keychain refused the key"}}`, http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]any{"data": map[string]any{
			"id":       existing.ID,
			"provider": existing.Kind,
			"name":     existing.Name,
			"kind":     "byok",
			"masked":   "••••" + lastN(token, 4),
			"replaced": true,
		}})
		return
	}

	if clash := s.nameTaken(name, ""); clash {
		// A name is how a person tells two connections apart and how an agent addresses one
		// (`passy/<connection>/<model>`), so two connections may not share one. Accepting the
		// duplicate produced two rows the panel drew identically, and a request naming that
		// name had to be routed by guessing which of them served the model.
		writeError(w, http.StatusConflict, fmt.Sprintf(
			"a connection named %q already exists; give this one a different name", name))
		return
	}

	id := settings.NewID()
	if err := s.cfg.Keys.Set(id, token); err != nil {
		http.Error(w, `{"error":{"message":"the keychain refused the key"}}`, http.StatusBadGateway)
		return
	}
	// The handle this connection's models are addressed by, offered rather than derived, so
	// the person can see it before an agent config depends on it.
	nick := strings.TrimSpace(body.Nick)
	if nick == "" {
		// A second subscription to the same provider cannot share the family's handle, or
		// every `claude/...` id would name two connections and the route would have to guess
		// which one spends. A number is the least surprising way to say "the other one".
		nick = cataloguePrefix("", "", kind, name)
		for taken, n := s.nickTaken(nick, ""), 2; taken; n++ {
			nick = fmt.Sprintf("%s-%d", cataloguePrefix("", "", kind, name), n)
			taken = s.nickTaken(nick, "")
		}
	}
	provider := settings.Provider{
		ID:          id,
		Name:        name,
		Nick:        nick,
		Kind:        kind,
		BaseURL:     strings.TrimSuffix(base, "/"),
		KeyID:       id,
		Fingerprint: keys.Fingerprint(token),
		Tail:        lastN(token, 4),
		LimitsOnly:  limitsOnly,
	}
	if err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		doc.Providers = append(doc.Providers, provider)
		if doc.ActiveProvider == "" {
			doc.ActiveProvider = provider.ID
		}
		return nil
	}); err != nil {
		_ = s.cfg.Keys.Delete(id)
		http.Error(w, `{"error":{"message":"could not save the provider"}}`, http.StatusInternalServerError)
		return
	}

	// Ask the endpoint whether it answers, so the page can call this connected or quote the
	// refusal in the same breath. A key the endpoint rejects used to look exactly like a
	// working connection until the first request went out, and "I added it and it does not
	// work" is what that reads as from outside.
	checked := s.probeProvider(provider)
	writeJSON(w, map[string]any{"data": map[string]any{
		"id":       provider.ID,
		"provider": provider.Kind,
		"name":     provider.Name,
		"kind":     "byok",
		"masked":   "••••" + tail(token, 4),
		"replaced": false,
		"checked":  checked,
	}})
}

// probeProvider asks a connection for its model list once, on the create path: the answer is
// the only way to tell a connection from a row that looks like one.
func (s *Server) probeProvider(p settings.Provider) map[string]any {
	if p.LimitsOnly {
		// A plan token has no model address, which is stated rather than missing.
		return map[string]any{"ok": true}
	}
	type answer struct {
		models int
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		models, err := s.fetchModels(p)
		done <- answer{len(models), err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			return map[string]any{"ok": false, "message": probeReason(got.err)}
		}
		return map[string]any{"ok": true, "models": got.models}
	case <-time.After(probeTimeout):
		return map[string]any{"ok": false, "message": "the endpoint did not answer in time"}
	}
}

// probeReason is a refusal as the panel can print it: the vendor's own sentence when it sent
// one, and the shape of the failure when it did not.
func probeReason(err error) string {
	var status *statusError
	if errors.As(err, &status) {
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(status.body), &body) == nil && body.Error.Message != "" {
			return "the endpoint refused the key: " + body.Error.Message
		}
		return "the endpoint answered " + strconv.Itoa(status.code)
	}
	if errors.Is(err, errNoKey) {
		return "the gateway cannot read this connection's key"
	}
	return "the endpoint did not answer: " + err.Error()
}

// replaceKey swaps the credential behind an existing connection and records what the new one
// looks like. The fingerprint is how a later "this key is already here" is answered, so
// leaving the old one behind made the next press of the same key a second connection.
func (s *Server) replaceKey(existing settings.Provider, token string) (string, bool) {
	if err := s.cfg.Keys.Set(existing.ID, token); err != nil {
		return "", false
	}
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID != existing.ID {
				continue
			}
			doc.Providers[i].Fingerprint = keys.Fingerprint(token)
			doc.Providers[i].Tail = lastN(token, 4)
		}
		return nil
	})
	return existing.ID, true
}

// sameEndpoint reports whether a connection is the one a create request names: same kind, same
// name (bar case and space) and the same address (bar a trailing slash). A different address
// under a taken name is a second endpoint, and stays a clash.
func sameEndpoint(existing settings.Provider, name, base, kind string) bool {
	if existing.Kind != kind {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(existing.Name), strings.TrimSpace(name)) {
		return false
	}
	return strings.EqualFold(
		strings.TrimSuffix(strings.TrimSpace(existing.BaseURL), "/"),
		strings.TrimSuffix(strings.TrimSpace(base), "/"),
	)
}

// withScheme gives a base URL the scheme somebody left off. "127.0.0.1:8341/v1" is a normal
// thing to type, and stored verbatim every call from that connection failed with "unsupported
// protocol scheme" while the row on the page looked healthy. Loopback and private addresses
// are http, everything else https.
// looksLikeAddress answers whether a stored secret is a URL rather than a key. It exists so a
// field mixed up with the one above it is named for what it is instead of being sent to an
// endpoint and read as a bad credential.
func looksLikeAddress(secret string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(secret))
	return strings.Contains(trimmed, "://") || strings.HasPrefix(trimmed, "http")
}

func withScheme(base string) string {
	if base == "" || strings.Contains(base, "://") {
		return base
	}
	host := base
	if i := strings.IndexAny(host, "/?"); i >= 0 {
		host = host[:i]
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if privateHost(strings.Trim(host, "[]")) {
		return "http://" + base
	}
	return "https://" + base
}

// privateHost is the set a person means as a bare host: loopback, a private range or a mDNS
// name. Anything else bare is a public name, where https is the only thing that works.
func privateHost(host string) bool {
	if host == "" {
		return false
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".local") || lower == "host.docker.internal" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// probeTimeout bounds the one question a create asks its endpoint. Long enough for a local
// or a nearby address to answer, short enough that the button does not look stuck.
const probeTimeout = 6 * time.Second

// limitsOnlyKinds are clients, not model APIs: their token reads a plan, and there is no
// OpenAI-shaped address a request could be carried to. Saving one without an address is what
// makes those rows connectable without inventing an endpoint.
var limitsOnlyKinds = map[string]bool{
	"cursor": true,
	"cline":  true,
	"kiro":   true,
	"trae":   true,
	"warp":   true,
	"devin":  true,
	"iflow":  true,
}

// writeError answers a refused write with the JSON shape the panel reads.
//
// http.Error writes text/plain, and a message built by hand around a name broke the moment the
// name contained a quote. Encoding it means the error is a document whatever the name is.
func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": message},
	})
}

// nameTaken reports whether another connection already goes by this name.
//
// Compared without case or surrounding space, and comparing only the name: `except` is the id
// of a connection that is allowed to hold it (a rename that does not change the name).
func (s *Server) nameTaken(name, except string) bool {
	wanted := strings.ToLower(strings.TrimSpace(name))
	if wanted == "" {
		return false
	}
	for _, existing := range s.cfg.Store.Snapshot().Providers {
		if existing.ID == except {
			continue
		}
		if strings.ToLower(strings.TrimSpace(existing.Name)) == wanted {
			return true
		}
	}
	return false
}

func defaultBaseURL(kind string) string {
	switch kind {
	case "openai":
		return "https://api.openai.com/v1"
	case "anthropic":
		return "https://api.anthropic.com/v1"
	case "google":
		return "https://generativelanguage.googleapis.com/v1beta"
	case "passy":
		// Our own endpoint is plain OpenAI-compatible, and also answers /v1/messages, so a
		// Claude-shaped agent pointed at this gateway reaches it without a translation.
		return "https://api.passy.ai/v1"
	}

	// The usage-based catalogue, one line each. A row whose base URL is empty stores a
	// connection that cannot carry a request: the key is saved, the row says "connected",
	// and every call fails at connect time. These are the addresses the vendors themselves
	// document, so a person who pastes a key has nothing else to fill in.
	switch kind {
	case "openrouter":
		return "https://openrouter.ai/api/v1"
	case "deepseek":
		return "https://api.deepseek.com/v1"
	case "groq":
		return "https://api.groq.com/openai/v1"
	case "nvidia":
		return "https://integrate.api.nvidia.com/v1"
	case "mistral":
		return "https://api.mistral.ai/v1"
	case "meta":
		return "https://api.llama.com/compat/v1"
	case "together":
		return "https://api.together.xyz/v1"
	case "fireworks":
		return "https://api.fireworks.ai/inference/v1"
	case "vercel":
		return "https://ai-gateway.vercel.sh/v1"
	case "lmstudio":
		// Local, no key required by a stock LM Studio, but the row needs an address and a
		// pasted placeholder so the connection has something to send.
		return "http://127.0.0.1:1234/v1"
	case "zai":
		return "https://api.z.ai/api/paas/v4"
	case "moonshot":
		// The coding plan, which is where a Kimi Code key or login spends from.
		return "https://api.kimi.com/coding"
	case "qwen":
		return "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
	case "minimax":
		return "https://api.minimax.io/v1"
	case "ollama-cloud":
		return "https://ollama.com/v1"
	case "opencode-zen":
		return "https://opencode.ai/zen/v1"
	case "opencode-go":
		// The Go plan's own address. It is an OpenAI-shaped surface, so a key saved on the
		// OpenCode Go row carries a request with no further translation.
		return "https://opencode.ai/inference/go/openai/v1"
	case "commandcode":
		// A subscription token, OpenAI-shaped, and the catalogue is discovered from the
		// same provider API the panel points at.
		return "https://api.commandcode.ai/provider"
	case "xiaomi":
		// MiMo Token Plan. The region is fixed to the default here because the token does
		// not say which one it belongs to; a connection that needs another region is a
		// custom endpoint with the address typed in.
		return "https://token-plan-cn.xiaomimimo.com"
	case "byteplus":
		return "https://ark.ap-southeast.bytepluses.com/api/coding"
	}
	return ""
}

// lastN is the visible identification of a secret: four characters, never more.
func lastN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func (s *Server) providerIDFromPath(path string) string {
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(parts) < 4 || parts[2] != "providers" {
		return ""
	}
	return parts[3]
}

func (s *Server) setProviderActive(w http.ResponseWriter, r *http.Request, active bool) {
	id := s.providerIDFromPath(r.URL.Path)
	if id == "" {
		http.NotFound(w, r)
		return
	}
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == id {
				doc.Providers[i].Disabled = !active
			}
		}
		// The default connection is still one: turning one off must not leave routing with
		// no preference at all.
		if active {
			doc.ActiveProvider = id
		} else if doc.ActiveProvider == id {
			doc.ActiveProvider = ""
		}
		return nil
	})
	writeJSON(w, map[string]any{"id": id, "status": activeOrDisabled(active)})
}

func (s *Server) removeProvider(w http.ResponseWriter, r *http.Request) {
	id := s.providerIDFromPath(r.URL.Path)
	if id == "" {
		http.NotFound(w, r)
		return
	}
	var keyID string
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		kept := make([]settings.Provider, 0, len(doc.Providers))
		for _, provider := range doc.Providers {
			if provider.ID == id {
				keyID = provider.KeyID
				continue
			}
			kept = append(kept, provider)
		}
		doc.Providers = kept
		// A card that still names this connection is a card promising a provider that is not
		// here: the panel cannot draw its row, cannot switch it off, and can only render a
		// mark that means nothing. Deleting a connection is what removes the mention.
		for i := range doc.Cards {
			kept := make([]string, 0, len(doc.Cards[i].Providers))
			for _, providerID := range doc.Cards[i].Providers {
				if providerID != id {
					kept = append(kept, providerID)
				}
			}
			doc.Cards[i].Providers = kept
		}
		if doc.ActiveProvider == id {
			doc.ActiveProvider = ""
			if len(kept) > 0 {
				doc.ActiveProvider = kept[0].ID
			}
		}
		return nil
	})
	if keyID != "" {
		// A subscription's bundle lives in a file, not the Keychain; leaving it behind
		// would leave a live token for a connection the user just removed.
		_ = s.removeSubscription(keyID)
		_ = s.cfg.Keys.Delete(keyID)
	}
	writeJSON(w, map[string]any{"data": map[string]any{"id": id}})
}
