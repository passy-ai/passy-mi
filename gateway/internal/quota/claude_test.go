package quota

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The shape the subscription route returns: two windows, one per billing period, each a
// share used and a reset stamp. Captured from a live plan response.
const claudeUsageBody = `{
  "five_hour": {"utilization": 37.5, "resets_at": "2026-11-18T18:40:00.000000+00:00"},
  "seven_day": {"utilization": 62.0, "resets_at": "2026-11-21T09:00:00+00:00"},
  "seven_day_opus": null,
  "seven_day_sonnet": {"utilization": 8.0, "resets_at": "2026-11-21T09:00:00+00:00"}
}`

func claudeFixture(t *testing.T, body string, status int) *ClaudeReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/oauth/usage" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("authorization = %q", got)
		}
		// The usage route refuses a request without the client's own identity; a reader
		// that forgets these three headers gets a 401 in production and a green test here.
		if got := r.Header.Get("anthropic-beta"); got != claudeBeta {
			t.Errorf("beta header = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != claudeUserAgent {
			t.Errorf("user-agent = %q", got)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &ClaudeReader{
		Token:  func() (string, error) { return "test-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

func TestClaudeReadsEveryWindowThePlanReports(t *testing.T) {
	windows, err := claudeFixture(t, claudeUsageBody, http.StatusOK).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 3 {
		t.Fatalf("windows = %d, want 3", len(windows))
	}
	byKind := map[string]Window{}
	for _, window := range windows {
		byKind[window.Kind] = window
	}
	if got := byKind["seven_day"].Used; got != 62 {
		t.Fatalf("weekly used = %v, want 62", got)
	}
	if got := byKind["seven_day"].ResetsAt.UTC().Format(time.RFC3339); got != "2026-11-21T09:00:00Z" {
		t.Fatalf("weekly reset = %s", got)
	}
	if byKind["five_hour"].Unit != UnitPercent {
		t.Fatalf("unit = %q, want percent", byKind["five_hour"].Unit)
	}
	if byKind["five_hour"].Provenance.Source != SourceVendor || byKind["five_hour"].Confidence != Live {
		t.Fatalf("provenance = %+v", byKind["five_hour"].Provenance)
	}
}

// Criterion: an expired token is a reported failure, never a repaired one. The reader must
// not attempt a refresh — rotating another app's credential is what signs its owner out.
func TestClaudeExpiredTokenIsReportedNotRefreshed(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	reader := &ClaudeReader{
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

// Criterion: a plan that reports nothing is an error, not four zero windows. A zero
// window would read as "nothing left" and block a plan that has plenty.
func TestClaudeEmptyPlanIsAnError(t *testing.T) {
	_, err := claudeFixture(t, `{}`, http.StatusOK).Windows()
	if err == nil || !strings.Contains(err.Error(), "no window") {
		t.Fatalf("err = %v, want a no-window error", err)
	}
}
