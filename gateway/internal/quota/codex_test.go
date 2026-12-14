package quota

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The shape a free account actually returned, captured from the live endpoint. Paying plans
// add a secondary window and credits; free has one, and null for everything else.
const freeUsage = `{
  "plan_type": "free",
  "rate_limit": {
    "allowed": true,
    "limit_reached": false,
    "primary_window": {
      "used_percent": 0,
      "limit_window_seconds": 2592000,
      "reset_after_seconds": 2592000,
      "reset_at": 1797520447
    },
    "secondary_window": null
  },
  "credits": {"has_credits": false, "unlimited": false, "balance": null},
  "rate_limit_reset_credits": {"available_count": 0, "applicable_available_count": 0}
}`

const proUsage = `{
  "plan_type": "pro",
  "rate_limit": {
    "allowed": false,
    "limit_reached": true,
    "primary_window": {"used_percent": 100, "limit_window_seconds": 18000, "reset_after_seconds": 3600, "reset_at": 0},
    "secondary_window": {"used_percent": 41, "limit_window_seconds": 604800, "reset_after_seconds": 384767, "reset_at": 0}
  },
  "credits": {"has_credits": true, "unlimited": false, "balance": 28263.2358130000},
  "rate_limit_reset_credits": {"available_count": 2}
}`

func codexFixture(t *testing.T, body string) (*CodexReader, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"test-token","account_id":"acct-0123456789"}}`
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("authorization header = %q", got)
		}
		if got := r.Header.Get("chatgpt-account-id"); got != "acct-0123456789" {
			t.Errorf("account header = %q", got)
		}
		if r.URL.Path != "/wham/usage" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	reader := &CodexReader{Home: home, Base: srv.URL, Now: func() time.Time { return time.Unix(1790000000, 0) }, Client: srv.Client()}
	return reader, srv
}

// A free account reports one thirty-day window and nulls everywhere else. Every one of those
// nulls is a case a reader can crash on, so the test pins them.
func TestCodexFreePlanWindows(t *testing.T) {
	reader, _ := codexFixture(t, freeUsage)
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(windows))
	}
	got := windows[0]
	// The free plan calls its thirty day allowance "primary". Called by its name, it was a
	// Session with a month countdown under it.
	if got.Kind != "monthly" || got.Span != 43200 || got.Plan != "free" || got.Used != 0 || got.Unit != UnitPercent {
		t.Fatalf("window = %+v", got)
	}
	if want := time.Unix(1797520447, 0); !got.ResetsAt.Equal(want) {
		t.Fatalf("resets at %v, want %v", got.ResetsAt, want)
	}
	if got.Source != SourceVendor || got.Confidence != Live {
		t.Fatalf("provenance = %+v", got.Provenance)
	}
	if got.Account != "acct" {
		t.Fatalf("account = %q", got.Account)
	}
}

// A paying account reports two windows; the second is the weekly one, and it must land on a
// different kind rather than overwriting the first.
func TestCodexPaidPlanWindows(t *testing.T) {
	reader, _ := codexFixture(t, proUsage)
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	// Named by their own lengths, not by the slot the vendor put them in: 18000 seconds is
	// the five hour window and 604800 is the week.
	if windows[0].Kind != "five_hour" || windows[0].Used != 100 || windows[0].Span != 300 {
		t.Fatalf("primary = %+v", windows[0])
	}
	if windows[1].Kind != "seven_day" || windows[1].Used != 41 || windows[1].Span != 10080 {
		t.Fatalf("secondary = %+v", windows[1])
	}
	// reset_at is 0 here, so the reader must fall back to reset_after_seconds.
	if want := time.Unix(1790000000, 0).Add(time.Duration(384767) * time.Second); !windows[1].ResetsAt.Equal(want) {
		t.Fatalf("secondary resets at %v, want %v", windows[1].ResetsAt, want)
	}
}

// A failed read is an error, never a window of zero: zero would read as "exhausted" and stop
// every request on the plan.
func TestCodexReadFailureIsAnError(t *testing.T) {
	home := t.TempDir()
	reader := &CodexReader{Home: home}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("a missing auth.json must be an error")
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("an unsigned CLI must be an error")
	}
}

// TestCodexLive reads the real endpoint for the account this machine is signed in to. It is
// the acceptance test from the plan: the number has to exist and be readable without a paid
// plan. Skipped unless PASSYBAR_LIVE_CODEX=1, so CI never depends on someone's login.
func TestCodexLive(t *testing.T) {
	if os.Getenv("PASSYBAR_LIVE_CODEX") != "1" {
		t.Skip("set PASSYBAR_LIVE_CODEX=1 to read the signed-in account")
	}
	windows, err := NewCodexReader().Windows()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range windows {
		t.Logf("codex %s plan=%s used=%.0f%% resets=%s (%s, %s)",
			w.Kind, w.Plan, w.Used, w.ResetsAt.Format(time.RFC3339), w.Source, w.Confidence)
	}
	if len(windows) == 0 {
		t.Fatal("no windows")
	}
}

// A paid plan reports more than a session and a week. Captured from the shapes the vendor
// emits: `rate_limits` with `primary`/`secondary` measured in minutes, a named pool per model
// family, and a separate code review pool. Every one of them is an allowance, so all of them
// are windows.
const plusUsage = `{
  "plan_type": "plus",
  "rate_limits": {
    "allowed": true,
    "limit_reached": false,
    "primary": {"used_percent": 42, "window_minutes": 300, "reset_after_seconds": 600},
    "secondary": {"used_percent": 17, "window_minutes": 10080, "reset_after_seconds": 600}
  },
  "additional_rate_limits": [
    {"limit_name": "GPT-5.3-Codex-Spark", "allowed": true,
     "primary": {"usedPercent": 3, "window_minutes": 300, "reset_after_seconds": 18000}}
  ],
  "code_review_rate_limits": {
    "primary": {"used_percent": 4, "window_minutes": 300, "reset_after_seconds": 900}
  }
}`

func TestCodexPaidPlanDrawsEveryPool(t *testing.T) {
	reader, _ := codexFixture(t, plusUsage)
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 4 {
		for _, w := range windows {
			t.Logf("got %s label=%q span=%d used=%v", w.Kind, w.Label, w.Span, w.Used)
		}
		t.Fatalf("windows = %d, want the session, the week, the named pool and code review", len(windows))
	}

	byKind := map[string]Window{}
	for _, w := range windows {
		byKind[w.Kind] = w
	}
	session, ok := byKind["five_hour"]
	if !ok {
		t.Fatalf("no five hour window: %v", byKind)
	}
	if session.Used != 42 || session.Span != 300 {
		t.Errorf("session = %v%%, span %d, want 42%% and 300", session.Used, session.Span)
	}
	if week := byKind["seven_day"]; week.Used != 17 || week.Span != 10080 {
		t.Errorf("week = %v%%, span %d, want 17%% and 10080", week.Used, week.Span)
	}

	named, ok := byKind["gpt-5-3-codex-spark:five_hour"]
	if !ok {
		t.Fatalf("the named pool is missing: %v", byKind)
	}
	// The label is the vendor's own name, so the panel has something to print that it did not
	// invent from a slug.
	if named.Label != "GPT-5.3-Codex-Spark" || named.Used != 3 {
		t.Errorf("named = %q %v%%, want the vendor's name and 3%%", named.Label, named.Used)
	}

	review, ok := byKind["code_review:five_hour"]
	if !ok {
		t.Fatalf("the code review pool is missing: %v", byKind)
	}
	if review.Label != "Code review" || review.Used != 4 {
		t.Errorf("review = %q %v%%, want Code review and 4%%", review.Label, review.Used)
	}
}

// The same named pool arrives keyed by its name on the websocket path. The reader is one
// reader, so it takes both.
func TestCodexNamedPoolsKeyedByName(t *testing.T) {
	body := `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":18000}},` +
		`"additional_rate_limits":{"GPT-5.3-Codex-Spark":{"allowed":true,` +
		`"primary":{"used_percent":9,"window_minutes":10080,"reset_after_seconds":60}}}}`
	reader, _ := codexFixture(t, body)
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want the session and the named pool", len(windows))
	}
	named := windows[1]
	if named.Label != "GPT-5.3-Codex-Spark" || named.Span != 10080 || named.Used != 9 {
		t.Errorf("named = %+v", named)
	}
	if named.Kind != "gpt-5-3-codex-spark:seven_day" {
		t.Errorf("kind = %q, want the name and the period", named.Kind)
	}
}
