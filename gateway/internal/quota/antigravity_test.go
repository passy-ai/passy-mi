package quota

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The shape the quota route returns: one bucket per model, each a remaining fraction. The last
// bucket carries no fraction, which is what a plan's non-metered entry looks like.
const antigravityQuotaBody = `{
  "buckets": [
    {"modelId": "gemini-3-pro", "tokenType": "REQUESTS", "remainingFraction": 0.78, "resetTime": "2026-12-02T00:00:00Z"},
    {"modelId": "gemini-3-flash", "tokenType": "REQUESTS", "remainingFraction": 0.25, "resetTime": "2026-12-02T00:00:00Z"},
    {"modelId": "", "tokenType": "TOKENS", "remainingFraction": 1, "resetTime": "2026-12-02T00:00:00Z"},
    {"modelId": "gemini-2-pro", "tokenType": "REQUESTS", "resetTime": "2026-12-02T00:00:00Z"}
  ]
}`

func antigravityFixture(t *testing.T, body string) *AntigravityReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer google-token" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		// The reader announces a real client of the family it is talking as, not the bare word.
		if got := r.Header.Get("User-Agent"); !strings.HasPrefix(got, "antigravity/") {
			t.Errorf("user agent = %q, want the antigravity client form", got)
		}
		if got := r.Header.Get("X-Goog-Api-Client"); got == "" {
			t.Error("x-goog-api-client is missing")
		}
		switch r.URL.Path {
		case antigravityCodeAssist:
			// loadCodeAssist names the project; without it the quota route answers 403.
			sent, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(sent), `"ideType":"ANTIGRAVITY"`) {
				t.Errorf("loadCodeAssist body = %q", sent)
			}
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"aicode-consumers"}`))
		case antigravityQuotaSummary:
			// A plan whose grouped route states nothing. The reader must fall back to the
			// per-model buckets rather than report a plan with no allowance, which is the shape
			// every tier this reader was first written against answered.
			_, _ = w.Write([]byte(`{"groups":[]}`))
		case antigravityQuota:
			// The quota route takes the project rather than an empty object: a body with no
			// project is the 403 this reader was fixed for.
			sent, _ := io.ReadAll(r.Body)
			if strings.TrimSpace(string(sent)) != `{"project":"aicode-consumers"}` {
				t.Errorf("body = %q, want the project loadCodeAssist named", sent)
			}
			_, _ = w.Write([]byte(body))
		default:
			t.Errorf("path = %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &AntigravityReader{
		Token:  func() (string, error) { return "google-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

// Criterion: one pool, one window. Every bucket carries the same token type and the same reset,
// so the panel draws one weekly limit at the fullest bucket rather than one row per model.
func TestAntigravityCollapsesOnePoolToOneWindow(t *testing.T) {
	windows, err := antigravityFixture(t, antigravityQuotaBody).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1: one pool behind every model", len(windows))
	}
	if windows[0].Used != 75 {
		t.Fatalf("used = %v, want the fullest bucket, 75", windows[0].Used)
	}
	// The buckets are spent and no cycle has been observed yet, so the period is not known and
	// the window says only what the vendor said: a pool, resetting at a time.
	if windows[0].Kind != "pool" || windows[0].Span != 0 {
		t.Fatalf("kind = %q span = %d, want a pool with no invented period",
			windows[0].Kind, windows[0].Span)
	}
}

// Criterion: the row can say which plan it is. The vendor names the tier only on
// loadCodeAssist, and the readable words are the ids (`free-tier` is Free), not the product
// name, which is the same word for every tier.
func TestAntigravityNamesThePlan(t *testing.T) {
	for _, testCase := range []struct {
		doc  string
		want string
	}{
		{`{"paidTier":{"id":"free-tier","name":"Antigravity Starter Quota"}}`, "Free"},
		{`{"paidTier":{"id":"standard-tier"},"currentTier":{"id":"free-tier"}}`, "Standard"},
		{`{"currentTier":{"id":"pro-tier"}}`, "Pro"},
		{`{"currentTier":{"name":"Antigravity"}}`, ""},
	} {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(testCase.doc), &doc); err != nil {
			t.Fatal(err)
		}
		if got := tierOf(doc); got != testCase.want {
			t.Errorf("tierOf(%s) = %q, want %q", testCase.doc, got, testCase.want)
		}
	}
}

// Criterion: a period comes from evidence. An untouched pool resets a full period from now, so
// that distance is the period: no guessing from a countdown and no hardcoded week.
func TestAnUntouchedPoolStatesItsPeriod(t *testing.T) {
	resetCadenceForTest(t)
	body := `{"buckets": [
		{"modelId": "gemini-3-pro", "tokenType": "WTUS", "remainingFraction": 1,
		 "resetTime": "2026-12-08T12:00:00Z"},
		{"modelId": "gemini-3-flash", "tokenType": "WTUS", "remainingFraction": 1,
		 "resetTime": "2026-12-08T12:00:00Z"}
	]}`
	windows, err := antigravityFixture(t, body).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(windows))
	}
	if windows[0].Span != 7*24*60 || windows[0].Kind != "seven_day" {
		t.Fatalf("kind = %q span = %d, want a week from an untouched pool", windows[0].Kind, windows[0].Span)
	}
}

// Criterion: after one cycle the interval between resets is the period, which is how a paid
// tier whose pool is five hours long is read correctly without a table of plans.
func TestThePeriodIsLearnedFromTheNextReset(t *testing.T) {
	resetCadenceForTest(t)
	spent := func(reset string) string {
		return `{"buckets": [{"modelId": "gemini-3-pro", "tokenType": "WTUS",
			"remainingFraction": 0.4, "resetTime": "` + reset + `"}]}`
	}
	reader := antigravityFixture(t, spent("2026-12-01T17:00:00Z"))
	first, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Span != 0 {
		t.Fatalf("span = %d on a spent pool with no history", first[0].Span)
	}

	// Same pool, one cycle later: the interval names the period.
	later := antigravityFixture(t, spent("2026-12-01T22:00:00Z"))
	second, err := later.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if second[0].Span != 5*60 || second[0].Kind != "five_hour" {
		t.Fatalf("kind = %q span = %d, want a five hour pool", second[0].Kind, second[0].Span)
	}
}

// Two pools are two windows, not one row per model behind each of them.
func TestTwoPoolsAreTwoWindows(t *testing.T) {
	resetCadenceForTest(t)
	body := `{"buckets": [
		{"modelId": "gemini-3-pro", "tokenType": "WTUS", "remainingFraction": 0.5,
		 "resetTime": "2026-12-02T00:00:00Z"},
		{"modelId": "gemini-3-flash", "tokenType": "WTUS", "remainingFraction": 0.9,
		 "resetTime": "2026-12-02T00:00:00Z"},
		{"modelId": "gemini-4-pro", "tokenType": "API", "remainingFraction": 0.25,
		 "resetTime": "2026-12-08T12:00:00Z"}
	]}`
	windows, err := antigravityFixture(t, body).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want one per pool", len(windows))
	}
	// 0.5 and 0.9 remaining in the first pool is 50% used, and 0.25 remaining in the second
	// is 75%: each pool reports its fullest bucket, not its emptiest.
	if windows[0].Used != 50 || windows[1].Used != 75 {
		t.Fatalf("used = %v/%v, want the fullest bucket of each pool", windows[0].Used, windows[1].Used)
	}
}

func resetCadenceForTest(t *testing.T) {
	t.Helper()
	cadenceMu.Lock()
	cadences = map[string]poolCadence{}
	cadenceMu.Unlock()
	t.Cleanup(func() {
		cadenceMu.Lock()
		cadences = map[string]poolCadence{}
		cadenceMu.Unlock()
	})
}

func TestAntigravityUnexpectedShapeNamesTheKeys(t *testing.T) {
	_, err := antigravityFixture(t, `{"error":{"code":403,"message":"quota unavailable"}}`).Windows()
	if err == nil || !strings.Contains(err.Error(), "keys [error]") {
		t.Fatalf("err = %v, want the observed keys", err)
	}
}

func TestAntigravityEmptyQuotaIsAnError(t *testing.T) {
	if _, err := antigravityFixture(t, `{"buckets":[]}`).Windows(); err == nil {
		t.Fatal("an empty quota returned windows")
	}
}

// Criterion: an expired token is a reported failure, never a repaired one. The reader must not
// attempt a refresh: rotating the login the pool holds is what signs its owner out.
func TestAntigravityExpiredTokenIsReportedNotRefreshed(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	reader := &AntigravityReader{
		Token:  func() (string, error) { return "expired-token", nil },
		Base:   srv.URL,
		Client: srv.Client(),
	}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("an unauthorized read returned windows")
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want exactly 1: no retry and no refresh", requests)
	}
}

// The grouped answer this machine's plan actually returned: two families, and the periods are
// stated. The Gemini group has a weekly limit, the Claude and GPT group has a weekly one and a
// five hour session, and only one of the three carries a reset stamp.
const antigravitySummaryBody = `{
  "groups": [
    {"displayName": "Gemini Models", "description": "Models within this group: Gemini Flash, Gemini Pro",
     "buckets": [
       {"bucketId": "gemini-weekly", "displayName": "Weekly Limit Remaining", "window": "weekly",
        "resetTime": "2026-12-21T10:17:57Z", "remainingFraction": 1}
     ]},
    {"displayName": "Claude and GPT models", "description": "Models within this group: Claude Opus, Claude Sonnet, GPT-OSS",
     "buckets": [
       {"bucketId": "3p-weekly", "displayName": "Weekly Limit Remaining", "window": "weekly",
        "remainingFraction": 0.6},
       {"bucketId": "3p-5h", "displayName": "Five Hour Limit Remaining", "window": "5h",
        "remainingFraction": 0.85}
     ]}
  ]
}`

func antigravitySummaryFixture(t *testing.T, summary string) *AntigravityReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case antigravityCodeAssist:
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"aicode-consumers"}`))
		case antigravityQuotaSummary:
			// The desktop form is the one the backend tells about the Claude and GPT pools. The
			// hub form is answered with Gemini's weekly limit alone, which is how a session
			// window went missing.
			if got := r.Header.Get("User-Agent"); strings.Contains(got, "hub/") {
				t.Errorf("summary user agent = %q, want the desktop form", got)
			}
			_, _ = w.Write([]byte(summary))
		default:
			t.Errorf("path = %s, want the grouped route to answer first", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &AntigravityReader{
		Token:  func() (string, error) { return "google-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

// Criterion: Antigravity publishes a session window, and the row must show it.
//
// The per-model route lists a bucket per model and no periods, so a free plan's buckets all
// shared one reset and the page drew a single Week. The grouped route states the periods, and a
// Claude and GPT group has both a five hour session and a week. Reading the first route and
// calling it "the plan" hid a window the vendor publishes.
func TestAntigravitySummaryShowsTheSessionAndBothFamilies(t *testing.T) {
	windows, err := antigravitySummaryFixture(t, antigravitySummaryBody).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 3 {
		for _, w := range windows {
			t.Logf("got kind=%s label=%q span=%d used=%v", w.Kind, w.Label, w.Span, w.Used)
		}
		t.Fatalf("windows = %d, want Gemini weekly and Claude/GPT session and weekly", len(windows))
	}
	byKind := map[string]Window{}
	for _, w := range windows {
		byKind[w.Kind] = w
	}
	session, ok := byKind["claude-gpt:five_hour"]
	if !ok {
		t.Fatalf("no session window: %v", byKind)
	}
	// The row has one label column, so the period rides in the label: two windows of one family
	// would otherwise read "Claude/GPT 0%" twice with nothing to tell them apart.
	if session.Label != "Claude/GPT 5h" || session.Span != 300 {
		t.Errorf("session = %+v, want the Claude/GPT family and five hours", session)
	}
	// 0.85 remaining is 15% used, and the arithmetic must not print 14.999999.
	if session.Used != 15 {
		t.Errorf("session used = %v, want 15", session.Used)
	}
	week := byKind["claude-gpt:seven_day"]
	if week.Label != "Claude/GPT 7d" {
		t.Errorf("week label = %q, want the family and the period", week.Label)
	}
	if week.Used != 40 || week.Span != 10080 {
		t.Errorf("claude/gpt week = %v%%, span %d, want 40 and 10080", week.Used, week.Span)
	}
	gemini := byKind["gemini:seven_day"]
	if gemini.Used != 0 || gemini.Span != 10080 {
		t.Errorf("gemini week = %v%%, span %d", gemini.Used, gemini.Span)
	}
	if got := gemini.ResetsAt.Format(time.RFC3339); got != "2026-12-21T10:17:57Z" {
		t.Errorf("gemini reset = %s, want the stamp the vendor sent", got)
	}
	// A bucket that states no reset says nothing, and a window with no stamp is drawn without a
	// countdown rather than with an invented one.
	if !week.ResetsAt.IsZero() {
		t.Errorf("claude/gpt week reset = %v, want none", week.ResetsAt)
	}
}

// Criterion: the quota summary is asked as the desktop app, not as the hub.
//
// The backend answers the same route differently per client family: the hub form is told about
// Gemini's weekly limit only, the desktop form is told about the Claude and GPT pools as well.
// Verified against the live route on 2026-12-14; four user agents were compared.
func TestAntigravityAsksAsTheDesktopApp(t *testing.T) {
	hub := antigravityUserAgent()
	desktop := antigravityDesktopUserAgent()
	if strings.Contains(desktop, "hub/") {
		t.Fatalf("desktop user agent = %q, still the hub form", desktop)
	}
	if !strings.HasPrefix(desktop, "antigravity/") || !strings.Contains(desktop, "Darwin/") {
		t.Fatalf("desktop user agent = %q, want antigravity/<version> Darwin/<arch>", desktop)
	}
	// The version is the SDK's, so a new client version does not have to be restated here.
	version := ""
	if at := strings.Index(hub, "hub/"); at >= 0 {
		rest := hub[at+len("hub/"):]
		if end := strings.IndexAny(rest, " ("); end > 0 {
			version = rest[:end]
		}
	}
	if version != "" && !strings.Contains(desktop, version) {
		t.Errorf("desktop user agent = %q, want the hub version %q in it", desktop, version)
	}
}
