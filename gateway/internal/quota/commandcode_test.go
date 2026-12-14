package quota

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The payload is the one a live GOAT account returned on 2026-12-08, cut to the fields this
// reader reads. It is kept as it arrived, `used`/`cap` as JSON numbers and the reset stamps in
// milliseconds, because that is the shape the reader has to survive.
const commandCodeCreditsFixture = `{
  "credits": {"belowThreshold": false, "creditThreshold": 0,
              "monthlyCredits": 29.6870930794, "purchasedCredits": 0, "freeCredits": 0},
  "windowLimits": {
    "limited": true, "exceeded": null,
    "fiveHour": {"used": 1.5403921797, "cap": 14, "exceeded": false, "resetAt": 1796735883679},
    "weekly":   {"used": 1.3709715885, "cap": 35, "exceeded": false, "resetAt": 1797324883487}
  },
  "sandboxAccess": true,
  "sandboxMinutes": {"usedMinutes": 0, "limitMinutes": 0, "overageUsd": 0, "resetAt": 1798761600000}
}`

func commandCodeFixture(t *testing.T, body string) *CommandCodeReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != commandCodeCredits {
			t.Errorf("path = %q, want %q", r.URL.Path, commandCodeCredits)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer commandcode-token" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &CommandCodeReader{
		Token:  func() (string, error) { return "commandcode-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

// The two windows the plan enforces are read as shares of their own caps, and the reset stamps
// arrive as unix milliseconds: 1796735883679 is a 2026 moment, and reading it as seconds would
// put it in 1970 with a countdown of five decades.
func TestCommandCodeReadsBothWindows(t *testing.T) {
	windows, err := commandCodeFixture(t, commandCodeCreditsFixture).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2 (five_hour, seven_day)", len(windows))
	}
	session := windows[0]
	if session.Kind != "five_hour" {
		t.Errorf("kind = %q, want five_hour", session.Kind)
	}
	// 1.5403921797 / 14 = 11.0028...
	if want := 11.0; session.Used < want-0.01 || session.Used > want+0.01 {
		t.Errorf("five_hour used = %v, want %v", session.Used, want)
	}
	if session.Unit != UnitPercent || session.Limit != 100 {
		t.Errorf("five_hour = %v %v, want percent/100", session.Unit, session.Limit)
	}
	if got := session.ResetsAt.UTC().Year(); got != 2026 {
		t.Errorf("five_hour resets_at year = %d, want 2026 (milliseconds read as seconds?)", got)
	}
	// 1.3709715885 / 35 = 3.9170...
	if want := 3.92; windows[1].Used < want-0.01 || windows[1].Used > want+0.01 {
		t.Errorf("seven_day used = %v, want %v", windows[1].Used, want)
	}
	if windows[1].Kind != "seven_day" {
		t.Errorf("kind = %q, want seven_day", windows[1].Kind)
	}
}

// A plan with no cap on a window has no percentage: dividing by zero would be an infinite bar.
// The window is dropped rather than drawn at 100%.
func TestCommandCodeSkipsAWindowWithNoCap(t *testing.T) {
	windows, err := commandCodeFixture(t, `{
      "credits": {"monthlyCredits": 5},
      "windowLimits": {"fiveHour": {"used": 2, "cap": 0}, "weekly": {"used": 1, "cap": 40, "resetAt": 1797324883487}}
    }`).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1: a cap of 0 is not a window", len(windows))
	}
	if windows[0].Kind != "seven_day" {
		t.Errorf("kept %q, want seven_day", windows[0].Kind)
	}
}

// The month's credits are the vendor's remaining balance, not a share, and there is no cap
// anywhere in the answer to divide by. It must not become a window with a guessed limit.
func TestCommandCodeDoesNotInventACreditsWindow(t *testing.T) {
	windows, err := commandCodeFixture(t, `{
      "credits": {"monthlyCredits": 29.6870930794},
      "windowLimits": {"fiveHour": {"used": 1, "cap": 14}, "weekly": {"used": 1, "cap": 35}}
    }`).Windows()
	if err != nil {
		t.Fatal(err)
	}
	for _, window := range windows {
		if window.Kind == "credits" {
			t.Fatal("a credits window was invented; the vendor never says what the month started with")
		}
	}
	if len(windows) != 2 {
		t.Errorf("windows = %d, want the two real ones", len(windows))
	}
}

// A 401 is the vendor refusing the key, and it must reach the panel as that rather than as an
// empty plan. The old model-list bug turned a 401 into a 404 about a URL nobody asked for.
func TestCommandCodeReportsAnAuthFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	reader := &CommandCodeReader{
		Token:  func() (string, error) { return "dead", nil },
		Base:   srv.URL,
		Client: srv.Client(),
	}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("a 401 read as a successful plan")
	}
}
