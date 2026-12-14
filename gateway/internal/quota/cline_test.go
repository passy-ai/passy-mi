package quota

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A plan's limits arrive nested, one object per allowance, with the counts under the names that
// release happened to use. The reader is written for exactly that: it walks for a cap and a
// second number rather than for a path.
const clineUsageBody = `{
  "success": true,
  "data": {
    "plan": "pro",
    "usageLimits": {
      "fiveHour": {"limit": 100, "used": 25, "resetAt": "2026-12-01T17:00:00Z"},
      "weekly": {"limit": 1000, "currentUsage": 400}
    }
  }
}`

func clineFixture(t *testing.T, body string) *ClineReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != clineQuota {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer cline-token" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &ClineReader{
		Token:  func() (string, error) { return "cline-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

func TestClineReadsEveryAllowanceThePlanReports(t *testing.T) {
	windows, err := clineFixture(t, clineUsageBody).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].Kind != "fiveHour" || windows[0].Used != 25 || windows[0].Limit != 100 {
		t.Fatalf("first window = %+v", windows[0])
	}
	if windows[1].Kind != "weekly" || windows[1].Used != 400 || windows[1].Limit != 1000 {
		t.Fatalf("second window = %+v", windows[1])
	}
	if want := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC); !windows[0].ResetsAt.Equal(want) {
		t.Fatalf("resets at %v, want %v", windows[0].ResetsAt, want)
	}
	if windows[0].Unit != UnitRequests || windows[0].Confidence != Live {
		t.Fatalf("window = %+v", windows[0])
	}
}

// Criterion: a reply with numbers in no recognizable pairing is an error naming the keys, and
// a lone number is not a window — a cap with no draw reads as "nothing used", which is a claim
// the vendor did not make.
func TestClineUnexpectedShapeNamesTheKeys(t *testing.T) {
	_, err := clineFixture(t, `{"success":true,"message":"no active plan"}`).Windows()
	if err == nil || !strings.Contains(err.Error(), "keys [message, success]") {
		t.Fatalf("err = %v, want the observed keys", err)
	}
	if _, err := clineFixture(t, `{"data":{"limit":100}}`).Windows(); err == nil {
		t.Fatal("a cap with no draw returned a window")
	}
}
