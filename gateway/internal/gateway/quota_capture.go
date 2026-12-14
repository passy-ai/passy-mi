package gateway

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/quota"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Quota headers are the vendor telling us, on every response, how much of a subscription is left.
//
// CLIProxyAPI reads its limits this way (sdk/cliproxy/auth/quota_signals.go) and it is the better
// half of the idea: it costs nothing, it cannot be rate limited because it rides traffic the user
// already sent, and it works on the refusal itself. A 429 carrying
// `anthropic-ratelimit-unified-...`-reset knows when the seat recovers, while an on-demand usage
// endpoint that answers 429 knows nothing.
//
//nolint:gochecknoglobals // the set is fixed by the vendors, not by this build
var quotaHeaderPrefixes = []string{
	"anthropic-ratelimit-unified-",
	"x-codex-",
	"x-ratelimit-",
}

const maxQuotaHeaders = 64

// quotaSnapshot is what the last response that carried signals said about one connection.
type quotaSnapshot struct {
	ObservedAt time.Time
	Signals    map[string]string
}

// quotaState is the whole set, keyed by connection id.
type quotaState struct {
	mu   sync.Mutex
	byID map[string]quotaSnapshot
}

// observeQuota records the quota headers of one proxied response.
//
// The snapshot is replaced rather than merged: a value such as `retry-after` only exists on the
// response that produced it, and merging would leave an expired limit visible forever. A response
// with no quota headers leaves the previous snapshot alone, because a transport failure is not
// evidence about a plan.
func (s *Server) observeQuota(provider settings.Provider, header http.Header) {
	signals := quotaSignals(header)
	if len(signals) == 0 {
		return
	}
	key := provider.ID
	if key == "" {
		key = provider.Name
	}
	if key == "" {
		return
	}
	s.quota.mu.Lock()
	defer s.quota.mu.Unlock()
	if s.quota.byID == nil {
		s.quota.byID = make(map[string]quotaSnapshot, 4)
	}
	s.quota.byID[key] = quotaSnapshot{ObservedAt: time.Now(), Signals: signals}
}

// quotaFor returns the last snapshot for a connection, if there is one.
func (s *Server) quotaFor(provider settings.Provider) (quotaSnapshot, bool) {
	key := provider.ID
	if key == "" {
		key = provider.Name
	}
	s.quota.mu.Lock()
	defer s.quota.mu.Unlock()
	snapshot, ok := s.quota.byID[key]
	return snapshot, ok
}

// quotaSignals keeps the headers that carry a limit, bounded and lowercased.
func quotaSignals(header http.Header) map[string]string {
	if len(header) == 0 {
		return nil
	}
	out := make(map[string]string, 8)
	for name, values := range header {
		if len(values) == 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(name))
		if !isQuotaHeader(lower) {
			continue
		}
		value := strings.TrimSpace(values[len(values)-1])
		if value == "" {
			continue
		}
		out[lower] = value
		if len(out) >= maxQuotaHeaders {
			break
		}
	}
	return out
}

func isQuotaHeader(lower string) bool {
	if lower == "retry-after" {
		return true
	}
	for _, prefix := range quotaHeaderPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// quotaWindows turns a snapshot into the windows a panel can draw.
//
// Only shapes that are documented by the header names themselves are parsed. Anything else is kept
// in the snapshot and reported as a signal, not invented into a percentage.
func (s *Server) quotaWindows(provider settings.Provider) []quota.Window {
	snapshot, ok := s.quotaFor(provider)
	if !ok {
		return nil
	}
	now := time.Now()
	var windows []quota.Window
	add := func(kind string, used float64, resets string) {
		windows = append(windows, quota.Window{
			Provider: provider.Kind,
			Kind:     kind,
			Used:     used,
			Unit:     quota.UnitPercent,
			ResetsAt: parseQuotaReset(resets, now),
			Provenance: quota.Provenance{
				Source: quota.SourceVendor, Confidence: quota.Live, AsOf: now,
			},
		})
	}

	for name, value := range snapshot.Signals {
		switch {
		// Claude's unified windows: anthropic-ratelimit-unified-<window>-<field>.
		case strings.HasPrefix(name, "anthropic-ratelimit-unified-"):
			rest := strings.TrimPrefix(name, "anthropic-ratelimit-unified-")
			fieldAt := strings.LastIndex(rest, "-")
			if fieldAt <= 0 {
				continue
			}
			window, field := rest[:fieldAt], rest[fieldAt+1:]
			switch field {
			case "utilization":
				if used, err := strconv.ParseFloat(value, 64); err == nil {
					// Utilization arrives as a fraction (0.42) or a percentage (42), depending on
					// the endpoint; the panel wants a percentage either way.
					if used <= 1 {
						used *= 100
					}
					add(normaliseQuotaWindow(window), used, "")
				}
			case "reset":
				fallthrough
			case "resets-at":
				// The window line already carries the percentage; the reset is attached to it.
			}
		}
	}

	// Attach Claude resets to the windows that were parsed, so a row can say when it frees up.
	resets := map[string]string{}
	for name, value := range snapshot.Signals {
		if !strings.HasPrefix(name, "anthropic-ratelimit-unified-") {
			continue
		}
		rest := strings.TrimPrefix(name, "anthropic-ratelimit-unified-")
		fieldAt := strings.LastIndex(rest, "-")
		if fieldAt <= 0 {
			continue
		}
		if field := rest[fieldAt+1:]; field == "reset" || field == "resets-at" {
			resets[normaliseQuotaWindow(rest[:fieldAt])] = value
		}
	}
	for index := range windows {
		if at, ok := resets[normaliseQuotaWindow(windows[index].Kind)]; ok {
			windows[index].ResetsAt = parseQuotaReset(at, now)
		}
	}

	// Codex reports percent used directly, optionally namespaced by limit name.
	for name, value := range snapshot.Signals {
		if !strings.HasPrefix(name, "x-codex-") {
			continue
		}
		rest := strings.TrimPrefix(name, "x-codex-")
		if !strings.HasSuffix(rest, "-used-percent") {
			continue
		}
		kind := strings.TrimSuffix(rest, "-used-percent")
		used, err := strconv.ParseFloat(value, 64)
		if err != nil {
			continue
		}
		add(kind, used, "")
	}

	sort.SliceStable(windows, func(i, j int) bool { return windows[i].Kind < windows[j].Kind })
	return windows
}

// parseQuotaReset reads the reset field of a quota header.
//
// Vendors put three shapes in it: an RFC 3339 timestamp, a Unix epoch in seconds, or a number of
// seconds from now. A value that is none of those yields the zero time, which the panel draws as
// "no reset known" rather than as 1970.
func parseQuotaReset(value string, now time.Time) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return time.Time{}
	}
	if seconds > 1e9 {
		return time.Unix(int64(seconds), 0)
	}
	if seconds <= 0 {
		return time.Time{}
	}
	return now.Add(time.Duration(seconds * float64(time.Second)))
}

// normaliseQuotaWindow gives a header's own window name the vendor's spelling, so the passive and
// requested paths merge into one row: a header saying `5h` and an endpoint saying `five_hour`
// describe the same allowance.
func normaliseQuotaWindow(kind string) string {
	switch strings.ToLower(kind) {
	case "5h":
		return "five_hour"
	case "7d":
		return "seven_day"
	case "7d-opus":
		return "seven_day_opus"
	case "7d-sonnet":
		return "seven_day_sonnet"
	}
	return kind
}
