package quota

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func cursorFixture(t *testing.T, body string) *CursorReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != cursorSummary {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer cursor-token" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &CursorReader{
		Token:  func() (string, error) { return "cursor-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

// Cursor reports a cap and what is left of it; the window carries the count drawn.
func TestCursorReadsIncludedAndRemaining(t *testing.T) {
	windows, err := cursorFixture(t, `{"plan_usage":{"included_requests":500,"remaining_requests":388}}`).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(windows))
	}
	got := windows[0]
	if got.Used != 112 || got.Limit != 500 {
		t.Fatalf("window = %+v, want 112 of 500 used", got)
	}
	if got.Unit != UnitRequests || got.Kind != "included_requests" {
		t.Fatalf("window = %+v", got)
	}
	if got.Source != SourceVendor || got.Confidence != Live {
		t.Fatalf("provenance = %+v", got.Provenance)
	}
}

// The object holding the counts has been named three ways, and any of them is an answer.
func TestCursorAcceptsEveryNameForTheScope(t *testing.T) {
	for _, body := range []string{
		`{"usage":{"included_requests":50,"remaining_requests":10}}`,
		`{"planUsage":{"included_requests":50,"remaining_requests":10}}`,
		`{"plan_usage":{"included":50,"remaining":10}}`,
	} {
		windows, err := cursorFixture(t, body).Windows()
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if len(windows) != 1 || windows[0].Used != 40 || windows[0].Limit != 50 {
			t.Fatalf("%s: windows = %+v", body, windows)
		}
	}
}

// Criterion: an unknown shape fails naming the keys that arrived, not with a zero window. The
// sentence is the whole point: it is what gets the next reader fixed in one pass.
func TestCursorUnexpectedShapeNamesTheKeys(t *testing.T) {
	_, err := cursorFixture(t, `{"enabled":true,"email":"a@example.com"}`).Windows()
	if err == nil || !strings.Contains(err.Error(), "keys [email, enabled]") {
		t.Fatalf("err = %v, want the observed keys", err)
	}
}

// When the scope was found but its fields moved, the error names the scope's own keys: that is
// the object the next person has to remap.
func TestCursorUnexpectedScopeNamesTheScopeKeys(t *testing.T) {
	_, err := cursorFixture(t, `{"plan_usage":{"used_requests":12}}`).Windows()
	if err == nil || !strings.Contains(err.Error(), "plan_usage has keys [used_requests]") {
		t.Fatalf("err = %v, want the scope's keys", err)
	}
}
