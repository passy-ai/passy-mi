package quota

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Defensive reads.
//
// Cursor, Cline and Kiro report counts, not shares, and none of them publishes a schema this
// package can pin: the account pages read private routes whose field names have moved between
// releases. So the walk below is by shape — an object carrying a cap and either a used or a
// remaining count is a window — and a document with no such object fails with the keys that
// did arrive, which is the sentence that gets the next reader fixed in one pass.
//
// Nothing here invents a number: an object with a cap and no second number is skipped rather
// than read as "nothing used", and an absent window is an error rather than a window of zero.

// allowanceCapKeys are the spellings these vendors use for the two numbers a count window needs.
// Each list names fields seen in a plan response in this space, and the first spelling present
// wins: a vendor that says `included_requests` means the same as one that says `limit`.
var (
	allowanceCapKeys = []string{
		"limit", "total", "entitlement", "included", "included_requests", "includedRequests",
		"usageLimit", "usage_limit", "max", "quota", "requests", "requestLimit",
		"requests_limit", "total_requests", "totalRequests",
	}
	allowanceUsedKeys = []string{
		"used", "used_requests", "usedRequests", "currentUsage", "current_usage", "consumed", "spent",
	}
	allowanceRemainingKeys = []string{
		"remaining", "remaining_requests", "remainingRequests", "remainingQuota", "remaining_quota",
	}
	// A window has to be named, so the vendor's own word for the allowance is tried before the
	// key the object was found under.
	allowanceNameKeys = []string{
		"type", "name", "displayName", "display_name", "title", "resourceType", "resource_type",
		"modelId", "model_id", "id",
	}
	allowanceResetKeys = []string{
		"resetTime", "reset_time", "resetAt", "reset_at", "resetsAt", "resets_at",
		"resetDate", "reset_date", "nextResetDate", "next_reset_date",
		"periodEnd", "period_end", "billing_cycle_end", "billingCycleEnd",
	}
	allowanceUnitKeys = []string{"unit", "unitType", "unit_type"}
)

// allowance is one count window found in a vendor document.
type allowance struct {
	Kind     string
	Used     float64
	Limit    float64
	Unit     Unit
	ResetsAt time.Time
}

// maxAllowanceDepth bounds the walk. A quota reply is a document a person can read, and a
// nested blob of bookkeeping must not turn a plan refresh into a tree traversal.
const maxAllowanceDepth = 4

// windowsFromDoc turns a decoded document into windows, or fails naming the keys it saw.
func windowsFromDoc(provider string, doc map[string]any, now time.Time) ([]Window, error) {
	var found []allowance
	collectAllowances(doc, "", 0, &found)
	windows := make([]Window, 0, len(found))
	for _, entry := range found {
		windows = append(windows, Window{
			Provider:   provider,
			Kind:       entry.Kind,
			Used:       entry.Used,
			Limit:      entry.Limit,
			Unit:       entry.Unit,
			ResetsAt:   entry.ResetsAt,
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}
	if len(windows) == 0 {
		return nil, fmt.Errorf("%s: unexpected usage shape: keys [%s]",
			provider, strings.Join(sortedKeys(doc), ", "))
	}
	return windows, nil
}

// collectAllowances walks a document depth first, keeping every object that reads as a window.
func collectAllowances(value any, key string, depth int, out *[]allowance) {
	if depth > maxAllowanceDepth {
		return
	}
	switch node := value.(type) {
	case map[string]any:
		if entry, ok := allowanceFrom(node, key); ok {
			*out = append(*out, entry)
		}
		// Sorted, so two reads of the same document list the same windows in the same order:
		// a map's iteration order is not a report.
		for _, child := range sortedKeys(node) {
			collectAllowances(node[child], child, depth+1, out)
		}
	case []any:
		for _, item := range node {
			collectAllowances(item, key, depth+1, out)
		}
	}
}

// allowanceFrom reads one object as a window, when it carries the two numbers a window needs.
func allowanceFrom(object map[string]any, key string) (allowance, bool) {
	limit, ok := numberFrom(object, allowanceCapKeys...)
	if !ok || limit <= 0 {
		// No cap is no window: an unlimited allowance has no share to draw, and a zero cap is
		// arithmetic the panel cannot render as a percentage of anything.
		return allowance{}, false
	}
	used, hasUsed := numberFrom(object, allowanceUsedKeys...)
	remaining, hasRemaining := numberFrom(object, allowanceRemainingKeys...)
	if !hasUsed && !hasRemaining {
		return allowance{}, false
	}
	entry := allowance{
		Kind:     allowanceName(object, key),
		Limit:    limit,
		Unit:     allowanceUnit(object),
		ResetsAt: timeFrom(object, allowanceResetKeys...),
	}
	if hasUsed {
		entry.Used = used
	} else {
		entry.Used = limit - remaining
	}
	// A plan may be past its cap — extra usage is an ordinary state, not an error — but a
	// negative draw is arithmetic rather than a report: the pair disagrees, and 0 is what that
	// means on screen.
	if entry.Used < 0 {
		entry.Used = 0
	}
	return entry, true
}

// allowanceName labels a window with the vendor's own word for it, falling back to the key the
// object was found under so a window never reaches the panel with an empty title.
func allowanceName(object map[string]any, key string) string {
	for _, name := range allowanceNameKeys {
		if value, ok := object[name].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if name := strings.TrimSpace(key); name != "" {
		return name
	}
	return "usage"
}

// allowanceUnit says whether a count is of requests or of tokens, when the vendor says. Requests
// is the default: every plan in this set counts requests unless it names a token bucket.
func allowanceUnit(object map[string]any) Unit {
	for _, key := range allowanceUnitKeys {
		if value, ok := object[key].(string); ok && strings.Contains(strings.ToLower(value), "token") {
			return UnitTokens
		}
	}
	return UnitRequests
}

// numberFrom returns the first of keys that holds a number. JSON numbers decode to float64, and
// a number that arrived as a string is deliberately not accepted: "12" where a count used to be
// is a shape change worth reporting, not worth coercing.
func numberFrom(object map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := object[key].(float64); ok {
			return value, true
		}
	}
	return 0, false
}

// timeFrom returns the first of keys that parses as a timestamp, in either the string form or
// the epoch-seconds form the vendors emit.
func timeFrom(object map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		switch value := object[key].(type) {
		case string:
			if at := parseTime(value); !at.IsZero() {
				return at
			}
		case float64:
			if value > 0 {
				return time.Unix(int64(value), 0)
			}
		}
	}
	return time.Time{}
}

// sortedKeys names a decoded document's fields in a stable order, so a failure sentence does
// not change between two reads of the same broken reply.
func sortedKeys[M ~map[string]V, V any](doc M) []string {
	keys := make([]string, 0, len(doc))
	for key := range doc {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
