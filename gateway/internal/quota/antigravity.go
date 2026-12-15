package quota

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
)

// AntigravityBase is the Cloud Code Assist host a signed-in Antigravity talks to.
const AntigravityBase = "https://cloudcode-pa.googleapis.com"

// antigravityQuota is the RPC that lists what is left. It is a method, not a resource: a typo
// in this path is a 404 that reads like an outage.
const antigravityQuota = "/v1internal:retrieveUserQuota"

// antigravityCodeAssist is the RPC that names the Cloud project the plan bills. The quota call
// is refused without it, so the two calls are one read.
const antigravityCodeAssist = "/v1internal:loadCodeAssist"

// antigravityQuotaSummary is the RPC a plan answers with its allowances already grouped the way
// a person reads them: one group per model family, each with the windows that family has.
//
// It is a different route from `retrieveUserQuota`, and the difference is the whole complaint
// that produced this code. The per-model route lists a bucket per model and no periods at all,
// so every bucket of a free plan shared one reset and the page drew a single "Week". The summary
// route states the periods: a Gemini group with a weekly limit, and a Claude and GPT group with a
// five hour session and a weekly limit. Reading the first route and calling the result "the plan"
// hid a window the vendor publishes.
const antigravityQuotaSummary = "/v1internal:retrieveUserQuotaSummary"

// antigravityAPIClient is the `x-goog-api-client` the reference client sets on its Cloud Code
// control-plane calls (`misc.AntigravityGoogAPIClientUA` in CLIProxyAPI). Its SDK does not
// export the value, so it is copied; the backend reads it as part of the client family.
const antigravityAPIClient = "gl-node/22.21.1"

// antigravityUserAgent is what the request announces.
//
// The backend serves Antigravity's own client family at this route, and only the full
// `antigravity/hub/<version> (aidev_client; os_type=…; arch=…; cl=…)` form names it: the bare
// word "antigravity" is what this reader used to send, and the reference sends the long form.
// The SDK ships the reference client's exact string, version, platform and changelist
// included, so it is borrowed rather than restated here.
func antigravityUserAgent() string {
	return sdkauth.AntigravityUserAgent()
}

// antigravityDesktopUserAgent is the same client as the desktop app instead of the hub.
//
// The backend answers these two families differently, and the difference is a whole allowance.
// Asked as `antigravity/hub/<version> …`, the quota summary reports one group: Gemini's weekly
// limit. Asked as `antigravity/<version> Darwin/<arch>`, it reports three buckets: that weekly
// limit, plus a five hour session and a weekly limit for the Claude and GPT models. The second
// form is the one the Antigravity app on this Mac sends, and the pools it names are real: the
// same answer that omits them is the one that made the row look like a plan with a single week.
//
// The version is taken from the hub string rather than restated, so it keeps step with the SDK.
func antigravityDesktopUserAgent() string {
	hub := antigravityUserAgent()
	version := ""
	if at := strings.Index(hub, "hub/"); at >= 0 {
		rest := hub[at+len("hub/"):]
		if end := strings.IndexAny(rest, " ("); end > 0 {
			version = rest[:end]
		}
	}
	if version == "" {
		version = "2.29.0"
	}
	arch := runtime.GOARCH
	if arch == "" {
		arch = "arm64"
	}
	return "antigravity/" + version + " Darwin/" + arch
}

// AntigravityReader reads the allowance of the Google plan an Antigravity login is signed in to.
//
// The route reports a remaining fraction per bucket, the way Gemini's does, and the window
// carries the used share: a list that mixes "78% left" with "22% used" is unreadable at a
// glance.
type AntigravityReader struct {
	// Token is where the credential comes from. Tests inject one; the default reads the
	// shared pool.
	Token  func() (string, error)
	Base   string // defaults to AntigravityBase
	Now    func() time.Time
	Client *http.Client
}

// NewAntigravityReader reads the Antigravity login the credential pool holds.
func NewAntigravityReader() *AntigravityReader {
	return &AntigravityReader{Token: antigravityToken, Base: AntigravityBase, Now: time.Now}
}

// antigravitySummary is the grouped answer: families, and the windows inside each.
type antigravitySummary struct {
	Groups []struct {
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Buckets     []struct {
			BucketID    string `json:"bucketId"`
			DisplayName string `json:"displayName"`
			// Window is the period's name: "5h", "weekly", "daily", "monthly". It is a name
			// rather than a length, so it is mapped, not measured.
			Window            string   `json:"window"`
			ResetTime         string   `json:"resetTime"`
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTimeAlt      string   `json:"reset_time"`
		} `json:"buckets"`
	} `json:"groups"`
}

// antigravityWindowSpan is the length a window name stands for. A name that is not one of the
// vendor's periods yields 0, which the row draws as a pool rather than as an invented week.
func antigravityWindowSpan(window string) int {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h", "five_hour", "fivehour", "session":
		return 5 * 60
	case "1d", "daily", "day":
		return 24 * 60
	case "7d", "weekly", "week":
		return 7 * 24 * 60
	case "30d", "monthly", "month":
		return 30 * 24 * 60
	}
	return 0
}

// antigravityPeriodWord is the period as the row prints it beside a family. Two windows of one
// family are otherwise indistinguishable: "Claude/GPT 0%" twice, one a five hour allowance and one
// a week, with nothing on the row to say which is which.
func antigravityPeriodWord(window string, span int) string {
	switch antigravityWindowSpan(window) {
	case 5 * 60:
		return "5h"
	case 24 * 60:
		return "1d"
	case 7 * 24 * 60:
		return "7d"
	case 30 * 24 * 60:
		return "30d"
	}
	if span > 0 {
		return antigravityPeriodWord("", span)
	}
	return ""
}

// antigravityFamily turns a group's display name into the two or three words a row can carry:
// "Claude and GPT models" is "Claude/GPT", "Gemini Models" is "Gemini".
func antigravityFamily(name string) string {
	family := strings.TrimSpace(name)
	for _, suffix := range []string{" models", " Models"} {
		family = strings.TrimSuffix(family, suffix)
	}
	family = strings.ReplaceAll(family, " and ", "/")
	if family == "" {
		return "Plan"
	}
	return family
}

// antigravityBucket is one allowance as the route reports it. The fraction is a pointer because
// a bucket that does not carry one says nothing a window can show, and reading the absent field
// as 0 would report a full bucket as fully spent.
type antigravityBucket struct {
	ModelID           string   `json:"modelId"`
	TokenType         string   `json:"tokenType"`
	RemainingFraction *float64 `json:"remainingFraction"`
	ResetTime         string   `json:"resetTime"`
}

// Windows reads one window per bucket the plan reports.
func (r *AntigravityReader) Windows() ([]Window, error) {
	if r.Token == nil {
		return nil, errors.New("antigravity: no credential source")
	}
	token, err := r.Token()
	if err != nil {
		return nil, fmt.Errorf("antigravity: %w", err)
	}
	project, err := r.project(token)
	if err != nil {
		return nil, err
	}
	// The grouped answer states each window's period, so it is preferred. A plan whose summary
	// route answers nothing falls through to the per-model buckets below, which is what every
	// tier this reader was written against used to return.
	if windows, err := r.summaryWindows(token, project); err == nil && len(windows) > 0 {
		return windows, nil
	}
	buckets, err := r.buckets(token, project)
	if err != nil {
		return nil, err
	}
	now := r.now()

	// Group the buckets by the moment they reset. A plan can serve more than one pool, and the
	// buckets are per model: eighteen rows for one allowance was the page's oldest complaint,
	// and one row per pool is the shape a person reads.
	type pool struct {
		reset      time.Time
		used       float64
		untouched  bool
		tokenTypes map[string]bool
	}
	order := make([]string, 0, len(buckets))
	pools := make(map[string]*pool, len(buckets))
	for _, bucket := range buckets {
		// A bucket with no fraction is not a bucket that is spent: it is a bucket that said
		// nothing, and 0 remaining is the one value that would stop every request on the plan.
		if bucket.RemainingFraction == nil {
			continue
		}
		if *bucket.RemainingFraction > 1 {
			return nil, errors.New("antigravity: the plan reports more than 100% remaining")
		}
		name := bucket.ModelID
		// Internal buckets are not allowances a person recognises: `chat_20706` and the two
		// `tab_*` previews are the vendor's own accounting names, and printing them made the
		// page look like it had invented sixteen rows in front of the real model list.
		if strings.HasPrefix(name, "chat_") || strings.HasPrefix(name, "tab_") {
			continue
		}
		used := roundPercent((1 - *bucket.RemainingFraction) * 100)
		reset := parseTime(bucket.ResetTime)
		key := reset.UTC().Format(time.RFC3339)
		group, ok := pools[key]
		if !ok {
			group = &pool{reset: reset, untouched: true, tokenTypes: map[string]bool{}}
			pools[key] = group
			order = append(order, key)
		}
		if used > group.used {
			group.used = used
		}
		if *bucket.RemainingFraction < 1 {
			group.untouched = false
		}
		if bucket.TokenType != "" {
			group.tokenTypes[bucket.TokenType] = true
		}
	}

	windows := make([]Window, 0, len(pools))
	for _, key := range order {
		group := pools[key]
		poolKey := "antigravity:" + tokenTypeOf(group.tokenTypes)
		span := learnPoolSpan(poolKey, group.reset, group.untouched, now)
		kind := windowKindForSpan(span)
		if kind == "" {
			// The vendor publishes a reset and no duration, so until one cycle has been seen
			// the period is not known and the row says the one true thing: it is a pool.
			kind = "pool"
		}
		windows = append(windows, Window{
			Provider:   "antigravity",
			Plan:       planName(),
			Kind:       kind,
			Span:       span,
			Used:       group.used,
			Unit:       UnitPercent,
			ResetsAt:   group.reset,
			Provenance: Provenance{Source: SourceVendor, Confidence: Live, AsOf: now},
		})
	}
	if len(windows) == 0 {
		return nil, errors.New("antigravity: the plan reports no allowance")
	}
	return windows, nil
}

// summaryWindows reads the grouped answer: one window per bucket the plan states, labelled with
// the family it belongs to because a plan that serves two families has two of each period.
func (r *AntigravityReader) summaryWindows(token, project string) ([]Window, error) {
	// The desktop form is the one told about the Claude and GPT pools. See
	// antigravityDesktopUserAgent.
	doc, err := r.postAs(token, antigravityQuotaSummary, map[string]any{"project": project}, antigravityDesktopUserAgent())
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var summary antigravitySummary
	if err := json.Unmarshal(encoded, &summary); err != nil {
		return nil, err
	}
	now := r.now()
	windows := make([]Window, 0, 4)
	for _, group := range summary.Groups {
		family := antigravityFamily(group.DisplayName)
		for _, bucket := range group.Buckets {
			// A bucket that states no fraction said nothing, and 0 remaining would stop every
			// request on the plan.
			if bucket.RemainingFraction == nil {
				continue
			}
			if *bucket.RemainingFraction > 1 {
				return nil, errors.New("antigravity: the plan reports more than 100% remaining")
			}
			span := antigravityWindowSpan(bucket.Window)
			kind := windowKindForSpan(span)
			if kind == "" {
				// A period this reader does not know. The window is still a window, so it is
				// drawn, and the name it carries keeps it from colliding with another family's.
				kind = "pool"
			}
			reset := parseTime(bucket.ResetTime)
			if reset.IsZero() {
				reset = parseTime(bucket.ResetTimeAlt)
			}
			label := family
			if word := antigravityPeriodWord(bucket.Window, span); word != "" {
				label = family + " " + word
			}
			windows = append(windows, Window{
				Provider: "antigravity",
				Plan:     planName(),
				Kind:     antigravityKindFamily(family) + ":" + kind,
				Label:    label,
				Span:     span,
				Used:     roundPercent((1 - *bucket.RemainingFraction) * 100),
				Unit:     UnitPercent,
				ResetsAt: reset,
				Provenance: Provenance{
					Source: SourceVendor, Confidence: Live, AsOf: now,
				},
			})
		}
	}
	return windows, nil
}

// antigravityKindFamily is the family as a key: "Claude/GPT" becomes "claude-gpt".
func antigravityKindFamily(family string) string {
	var slug strings.Builder
	dash := false
	for _, r := range strings.ToLower(family) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			slug.WriteRune(r)
			dash = false
		case !dash && slug.Len() > 0:
			slug.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(slug.String(), "-")
}

// A pool's period, learned rather than assumed.
//
// The quota route publishes a reset instant and nothing else: no five hours, no seven days. The
// old code asserted "a week" for any plan whose buckets agreed on a reset, which is only true of
// the tier it was written against. Two facts are honest ones:
//
//   - a pool that has never been touched resets a full period from now, so that distance is the
//     period;
//   - from the next reset on, the interval between two resets is the period, whatever the tier.
type poolCadence struct {
	reset time.Time
	span  int
}

var (
	cadenceMu sync.Mutex
	cadences  = map[string]poolCadence{}
)

// learnPoolSpan returns the pool's period in minutes, or 0 while it is not known.
func learnPoolSpan(key string, reset time.Time, untouched bool, now time.Time) int {
	if reset.IsZero() {
		return 0
	}
	cadenceMu.Lock()
	defer cadenceMu.Unlock()
	previous := cadences[key]
	span := previous.span
	switch {
	case !previous.reset.IsZero() && !previous.reset.Equal(reset):
		if minutes := int(reset.Sub(previous.reset).Minutes()); plausibleSpan(minutes) {
			span = minutes
		}
	case span == 0 && untouched:
		// Rounded up to the hour: the distance is read a minute or two after the reset went out,
		// and "10079 minutes" is a week with the arithmetic showing.
		if minutes := int(reset.Sub(now).Minutes()); plausibleSpan(minutes) {
			if minutes >= 60 {
				minutes = (minutes + 59) / 60 * 60
			}
			span = minutes
		}
	}
	if span == 0 {
		delete(cadences, key)
		cadences[key] = poolCadence{reset: reset}
		return 0
	}
	cadences[key] = poolCadence{reset: reset, span: span}
	return span
}

// plausibleSpan keeps a clock skew, a year old stamp or a sub-minute window from becoming a
// period: an hour to forty days is the range a subscription allowance lives in.
func plausibleSpan(minutes int) bool {
	return minutes >= 60 && minutes <= 40*24*60
}

// tokenTypeOf names a pool by the vendor's own word for it, or "pool" when the buckets in it
// disagree, so two pools are not remembered as one.
func tokenTypeOf(types map[string]bool) string {
	if len(types) != 1 {
		return "pool"
	}
	for name := range types {
		return name
	}
	return "pool"
}

func (r *AntigravityReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Project names the Cloud project the plan bills. The generation path needs the same
// answer the quota read does, and it has to ask the same way: the reader sends the client
// family, the metadata and the API-client header the backend recognises. Asking with a
// different body is what left the envelope without a project, and the backend answered
// that with 429 "Resource has been exhausted" rather than with its real complaint.
func (r *AntigravityReader) Project(token string) (string, error) {
	return r.project(token)
}

// project asks the plan which Cloud project the quota belongs to.
//
// The quota route is refused with `403 PERMISSION_DENIED (#3501 "You do not have a valid
// license of this product")` for a body that names no project, whatever the User-Agent says.
// loadCodeAssist is where the reference client reads it, and it is not a secret: the project
// names the subscription, not the credential.
func (r *AntigravityReader) project(token string) (string, error) {
	payload := struct {
		Metadata struct {
			IDEType string `json:"ideType"`
		} `json:"metadata"`
	}{}
	payload.Metadata.IDEType = "ANTIGRAVITY"
	doc, err := r.post(token, antigravityCodeAssist, payload)
	if err != nil {
		return "", fmt.Errorf("antigravity: load project: %w", err)
	}
	// The id arrives as a string on one plan and as `{"id": …}` on another.
	var id string
	if json.Unmarshal(doc["cloudaicompanionProject"], &id) != nil || strings.TrimSpace(id) == "" {
		var object struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(doc["cloudaicompanionProject"], &object) != nil || object.ID == "" {
			return "", errors.New("antigravity: the plan names no project")
		}
		id = object.ID
	}
	// The tier is on the same document. It is the plan's name, and without it the row read
	// "a bare address" where every other subscription reads "Pro (address)".
	debugMu.Lock()
	debugAntigravityPlan = tierOf(doc)
	if encoded, marshalErr := json.Marshal(doc); marshalErr == nil {
		debugAntigravityTiers = encoded
	}
	debugMu.Unlock()
	return strings.TrimSpace(id), nil
}

// tierOf reads which plan the account is on out of loadCodeAssist.
//
// The names are not plans: `currentTier.name` is the product ("Antigravity") and `paidTier.name`
// is a sentence ("Antigravity Starter Quota"). The ids are the vocabulary the vendor bills by,
// and they read as the word a person uses: `free-tier` is Free, `standard-tier` is Standard.
func tierOf(doc map[string]json.RawMessage) string {
	for _, key := range []string{"paidTier", "currentTier"} {
		raw, ok := doc[key]
		if !ok {
			continue
		}
		var tier struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &tier) != nil || strings.TrimSpace(tier.ID) == "" {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(tier.ID))
		id = strings.TrimSuffix(id, "-tier")
		id = strings.TrimSuffix(id, "_tier")
		if id == "" {
			continue
		}
		return strings.ToUpper(id[:1]) + id[1:]
	}
	return ""
}

// The last documents the vendor sent, and the lock around them: a debug read must never race a
// quota read that is mid-flight.
var (
	debugMu               sync.Mutex
	debugAntigravity      json.RawMessage
	debugAntigravityPlan  string
	debugAntigravityTiers json.RawMessage
	debugDevin            json.RawMessage
)

// DevinPayload is the last parsed Devin status document, for the debug route.
func DevinPayload() json.RawMessage {
	debugMu.Lock()
	defer debugMu.Unlock()
	return debugDevin
}

// TiersPayload is the last raw loadCodeAssist document, for the debug route.
func TiersPayload() json.RawMessage {
	debugMu.Lock()
	defer debugMu.Unlock()
	return debugAntigravityTiers
}

// planName is the tier the last loadCodeAssist named, and empty before any read.
func planName() string {
	debugMu.Lock()
	defer debugMu.Unlock()
	return debugAntigravityPlan
}

// VendorPayload is the last raw Antigravity quota document, for the debug route.
func VendorPayload() json.RawMessage {
	debugMu.Lock()
	defer debugMu.Unlock()
	return debugAntigravity
}

func (r *AntigravityReader) buckets(token, project string) ([]antigravityBucket, error) {
	payload := struct {
		Project string `json:"project"`
	}{Project: project}
	doc, err := r.post(token, antigravityQuota, payload)
	if err != nil {
		return nil, fmt.Errorf("antigravity: quota: %w", err)
	}
	// Kept verbatim so a mapping can be written against what the vendor sent rather than
	// against a guess. Read by `GET /v1/debug/vendor/antigravity`.
	if encoded, marshalErr := json.Marshal(doc); marshalErr == nil {
		debugMu.Lock()
		debugAntigravity = encoded
		debugMu.Unlock()
	}
	// The document is read before the buckets are: a reply that carries no buckets is a shape
	// this reader does not know, and it has to fail with the keys it did send rather than with
	// an empty list that reads as "nothing left".
	raw, ok := doc["buckets"]
	if !ok {
		return nil, fmt.Errorf("antigravity: unexpected quota shape: keys [%s]",
			strings.Join(sortedKeys(doc), ", "))
	}
	var buckets []antigravityBucket
	if err := json.Unmarshal(raw, &buckets); err != nil {
		return nil, fmt.Errorf("antigravity: unexpected quota shape: buckets: %w", err)
	}
	return buckets, nil
}

// post sends one Cloud Code call as the reference client does: the hub User-Agent, the
// x-goog-api-client header, and a JSON body. The reply is returned as its top-level members so
// the caller can tell an absent key from an empty one.
func (r *AntigravityReader) post(token, path string, payload any) (map[string]json.RawMessage, error) {
	return r.postAs(token, path, payload, antigravityUserAgent())
}

// postAs is the same call under a chosen client family.
func (r *AntigravityReader) postAs(token, path string, payload any, userAgent string) (map[string]json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	base := r.Base
	if base == "" {
		base = AntigravityBase
	}
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Goog-Api-Client", antigravityAPIClient)
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return doc, nil
}

// antigravityToken reads the Antigravity login from the shared pool.
func antigravityToken() (string, error) {
	login, err := poolLoginFor("antigravity")
	if err != nil {
		return "", fmt.Errorf("antigravity: %w", err)
	}
	return login.Token, nil
}
