package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// CursorBase is the Cursor client API that reports a plan's usage.
const CursorBase = "https://api2.cursor.sh"

// cursorSummary is the account summary the editor itself reads. It is a private route and the
// name is worth spelling out: a typo in it is a 404 that reads like an outage.
const cursorSummary = "/auth/usage-summary"

// CursorReader reads a Cursor plan's included request allowance.
//
// Cursor does not publish this shape. It is the summary the editor's own account page reads,
// and it has moved between releases, so the two counts are looked for under the three names the
// object has carried. A document that does not carry them fails with the keys it did send — a
// guessed zero would read as "nothing left" and stop a plan that has plenty.
type CursorReader struct {
	Token  func() (string, error)
	Base   string // defaults to CursorBase
	Now    func() time.Time
	Client *http.Client
}

// NewCursorReader reads the Cursor login the credential pool holds.
func NewCursorReader() *CursorReader {
	return &CursorReader{Token: cursorToken, Base: CursorBase, Now: time.Now}
}

// cursorScopeKeys are the names the summary has given the object holding the plan's counts.
var cursorScopeKeys = []string{"plan_usage", "usage", "planUsage"}

var (
	cursorIncludedKeys = []string{
		"included_requests", "includedRequests", "included",
		"total_requests", "totalRequests", "limit",
	}
	cursorRemainingKeys = []string{"remaining_requests", "remainingRequests", "remaining"}
)

// Windows reads the plan's monthly allowance. Cursor reports one cap per account, not one per
// model, so this is a single window.
func (r *CursorReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("cursor: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("cursor: %w", err)
	}
	doc, err := r.summary(token)
	if err != nil {
		return nil, err
	}
	now := r.now()

	scope, name := cursorScope(doc)
	if scope == nil {
		return nil, fmt.Errorf("cursor: unexpected usage shape: keys [%s]",
			strings.Join(sortedKeys(doc), ", "))
	}
	included, hasIncluded := numberFrom(scope, cursorIncludedKeys...)
	remaining, hasRemaining := numberFrom(scope, cursorRemainingKeys...)
	if !hasIncluded || !hasRemaining {
		// Naming the section as well as the document is what saves a second round trip: the
		// keys that changed are the ones inside it.
		return nil, fmt.Errorf("cursor: unexpected usage shape: %s has keys [%s]",
			name, strings.Join(sortedKeys(scope), ", "))
	}
	if included <= 0 {
		return nil, fmt.Errorf("cursor: %s reports no included requests", name)
	}
	used := included - remaining
	if used < 0 {
		used = 0
	}
	return []Window{{
		Provider:   "cursor",
		Kind:       "included_requests",
		Used:       used,
		Limit:      included,
		Unit:       UnitRequests,
		Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
	}}, nil
}

func (r *CursorReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// cursorScope finds the object holding the counts, and names the key it was under so a failure
// can say which one was read.
func cursorScope(doc map[string]any) (map[string]any, string) {
	for _, key := range cursorScopeKeys {
		if object, ok := doc[key].(map[string]any); ok {
			return object, key
		}
	}
	return nil, ""
}

func (r *CursorReader) summary(token string) (map[string]any, error) {
	base := r.Base
	if base == "" {
		base = CursorBase
	}
	req, err := http.NewRequest(http.MethodGet, base+cursorSummary, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cursor: usage: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cursor: usage: %s", res.Status)
	}
	var doc map[string]any
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("cursor: decode usage: %w", err)
	}
	return doc, nil
}

// cursorToken reads the Cursor login from the shared pool.
func cursorToken() (string, error) {
	login, err := poolLoginFor("cursor")
	if err != nil {
		return "", fmt.Errorf("cursor: %w", err)
	}
	return login.Token, nil
}
