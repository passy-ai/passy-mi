package quota

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const copilotBody = `{
  "copilot_plan": "individual",
  "quota_reset_date": "2026-12-01T00:00:00Z",
  "quota_snapshots": {
    "chat": {"entitlement": 300, "remaining": 225, "percent_remaining": 75.0, "unlimited": false},
    "completions": {"entitlement": 2000, "remaining": 2000, "unlimited": false},
    "premium_interactions": {"entitlement": 0, "remaining": 0, "unlimited": true}
  }
}`

func copilotFixture(t *testing.T) *CopilotReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/copilot_internal/user" {
			t.Errorf("path = %q", r.URL.Path)
		}
		// The internal route takes the `token` prefix, not `Bearer`: GitHub's own client sends
		// it that way, and the panel is asking the question that client asks.
		if got := r.Header.Get("Authorization"); got != "token gh-token" {
			t.Errorf("authorization = %q", got)
		}
		if r.Header.Get("Editor-Version") == "" || r.Header.Get("User-Agent") == "" {
			t.Error("the internal route needs a client identity")
		}
		_, _ = w.Write([]byte(copilotBody))
	}))
	t.Cleanup(srv.Close)
	return &CopilotReader{
		Token:  func() (string, error) { return "gh-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

func TestCopilotConvertsRemainingIntoUsed(t *testing.T) {
	windows, err := copilotFixture(t).Windows()
	if err != nil {
		t.Fatal(err)
	}
	// The unlimited allowance is not a window: it has no share to draw.
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].Kind != "chat" || windows[1].Kind != "completions" {
		t.Fatalf("order = %q, %q; want chat then completions", windows[0].Kind, windows[1].Kind)
	}
	if got := windows[0].Used; got != 25 {
		t.Fatalf("chat used = %v, want 25", got)
	}
	if windows[0].Unit != UnitRequests || windows[0].Limit != 300 {
		t.Fatalf("chat window = %+v", windows[0])
	}
	if got := windows[1].Used; got != 0 {
		t.Fatalf("completions used = %v, want 0", got)
	}
	if got := windows[0].ResetsAt.UTC().Format(time.RFC3339); got != "2026-12-01T00:00:00Z" {
		t.Fatalf("reset = %s", got)
	}
}

// Criterion: a seat with nothing but unlimited allowances has nothing to draw, and saying
// so is better than drawing an unlimited window as 0%.
func TestCopilotOnlyUnlimitedIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"quota_snapshots":{"chat":{"entitlement":0,"remaining":0,"unlimited":true}}}`))
	}))
	t.Cleanup(srv.Close)
	reader := &CopilotReader{
		Token:  func() (string, error) { return "gh-token", nil },
		Base:   srv.URL,
		Client: srv.Client(),
	}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("an unlimited-only seat returned windows")
	}
}

// Criterion: the share the seat's own client displays wins over the pair when both arrived —
// after a mid-cycle plan change the two disagree, and the panel shows what the vendor's page
// shows. The reset date also carries a second name on newer seats.
func TestCopilotPrefersReportedShareAndNewerResetName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"copilot_plan": "business",
			"reset_date": "2027-01-01T00:00:00Z",
			"quota_snapshots": {"chat": {"entitlement": 300, "remaining": 300, "percent_remaining": 50.0}}
		}`))
	}))
	t.Cleanup(srv.Close)
	reader := &CopilotReader{
		Token:  func() (string, error) { return "gh-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(windows))
	}
	if got := windows[0].Used; got != 50 {
		t.Fatalf("used = %v, want the reported share (50), not the pair (0)", got)
	}
	if got := windows[0].ResetsAt.UTC().Format(time.RFC3339); got != "2027-01-01T00:00:00Z" {
		t.Fatalf("reset = %s, want reset_date", got)
	}
}
