package quota

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The two-call shape: the quota route needs the project the assist route names.
func geminiFixture(t *testing.T, buckets string) *GeminiReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gemini-token" {
			t.Errorf("authorization = %q", got)
		}
		switch r.URL.Path {
		case geminiLoadAssist:
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"project-123"}`))
		case geminiQuota:
			_, _ = w.Write([]byte(`{"buckets":` + buckets + `}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &GeminiReader{
		Token:  func() (string, error) { return "gemini-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

// Criterion: Gemini reports what is *left* and the panel shows what is *used*. Mixing the
// two conventions in one list is the bug this test exists to catch.
func TestGeminiReportsUsedAndSortsWorstFirst(t *testing.T) {
	reader := geminiFixture(t, `[
		{"modelId":"gemini-3-pro","remainingFraction":0.9,"resetTime":"2026-11-19T00:00:00Z"},
		{"modelId":"gemini-3-flash","remainingFraction":0.25,"resetTime":"2026-11-19T00:00:00Z"}
	]`)
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].Kind != "gemini-3-flash" {
		t.Fatalf("first window = %q, want the emptier model first", windows[0].Kind)
	}
	if got := windows[0].Used; got != 75 {
		t.Fatalf("used = %v, want 75", got)
	}
	if got := windows[1].Used; got != 10 {
		t.Fatalf("profitable model used = %v, want 10", got)
	}
}

func TestGeminiEmptyQuotaIsAnError(t *testing.T) {
	if _, err := geminiFixture(t, `[]`).Windows(); err == nil {
		t.Fatal("an empty quota returned windows")
	}
}

// Criterion: a plan that names no project is a failure, not a zero window — the quota
// route cannot answer without one, and silence would read as "nothing left".
func TestGeminiWithoutProjectFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	reader := &GeminiReader{
		Token:  func() (string, error) { return "gemini-token", nil },
		Base:   srv.URL,
		Client: srv.Client(),
	}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("a plan with no project returned windows")
	}
}
