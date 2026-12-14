package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/limits"
)

// seriesFor asks the real handler for a window and decodes its buckets.
func seriesFor(t *testing.T, days int, appends func(*limits.Ledger)) []map[string]any {
	t.Helper()
	ledger, err := limits.Open(t.TempDir() + "/usage.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	if appends != nil {
		appends(ledger)
	}
	srv := New(Config{Ledger: ledger})

	path := "/v1/usage/series?range=1d"
	if days > 1 {
		path = "/v1/usage/series?range=" + map[int]string{3: "3d", 7: "7d", 15: "15d", 30: "30d", 180: "6m"}[days]
	}
	recorder := httptest.NewRecorder()
	srv.series(recorder, httptest.NewRequest(http.MethodGet, path, nil))

	var payload struct {
		Bucket  string           `json:"bucket"`
		Buckets []map[string]any `json:"buckets"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("%s: %v", recorder.Body.String(), err)
	}
	return payload.Buckets
}

// Criterion: the chart gets a column per unit of time, not one slab per day with
// traffic. A single bar filling the panel is the failure this exists to prevent.
func TestSeriesAlwaysHasChartDensity(t *testing.T) {
	now := time.Now()
	traffic := func(ledger *limits.Ledger) {
		for i := 0; i < 40; i++ {
			at := now.Add(-time.Duration(i) * 37 * time.Minute)
			if err := ledger.Append(limits.Record{
				At: at, Provider: "p1", Model: "claude-haiku-4-5",
				InputTokens: 10, OutputTokens: 4,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, days := range []int{1, 3, 7, 15, 30} {
		buckets := seriesFor(t, days, traffic)
		if len(buckets) < 20 || len(buckets) > 33 {
			t.Fatalf("%d-day window drew %d bars, want 20–33", days, len(buckets))
		}
	}

	// A window wider than the list of steps still has to be a chart, not a bar.
	if buckets := seriesFor(t, 180, traffic); len(buckets) < 20 || len(buckets) > 33 {
		t.Fatalf("6-month window drew %d bars", len(buckets))
	}
}

// Criterion: quiet time is a column too. A gap in the axis is the difference between
// "nothing happened at 03:00" and "the chart skipped 03:00".
func TestSeriesKeepsEmptyBuckets(t *testing.T) {
	now := time.Now()
	buckets := seriesFor(t, 1, func(ledger *limits.Ledger) {
		for i := 0; i < 24; i += 6 {
			_ = ledger.Append(limits.Record{
				At: now.Add(-time.Duration(i) * time.Hour), Provider: "p1", Model: "m",
				InputTokens: 100, OutputTokens: 10,
			})
		}
	})
	empty := 0
	for _, bucket := range buckets {
		if tokens, _ := bucket["tokens"].(float64); tokens == 0 {
			empty++
		}
	}
	if empty == 0 {
		t.Fatal("every bucket has traffic; empty time is missing from the axis")
	}
}

// Criterion: an empty ledger is still a grid of buckets, so the panel's empty state is
// "no traffic in this window" rather than a chart with nothing to draw against.
func TestSeriesWithNoTrafficStillHasBuckets(t *testing.T) {
	buckets := seriesFor(t, 1, nil)
	// A rolling 24-hour window that starts at 10:47 draws the partial 10:00 column and
	// the current one, so 24 or 25 is the honest count; what matters is that it is a
	// day's worth of hours, not one bar.
	if len(buckets) < 24 || len(buckets) > 26 {
		t.Fatalf("empty one-day window drew %d buckets, want 24–26", len(buckets))
	}
}

// Criterion: a segment reports the requests it holds, not a constant zero. The panel draws
// a tooltip per model, and "18 tokens, 0 requests" is a number nobody can act on.
func TestSeriesSegmentCountsRequests(t *testing.T) {
	at := time.Now().Add(-90 * time.Minute)
	buckets := seriesFor(t, 1, func(ledger *limits.Ledger) {
		for i := 0; i < 2; i++ {
			if err := ledger.Append(limits.Record{
				At: at.Add(time.Duration(i) * time.Minute), Provider: "cliproxy", Model: "stub-model",
				InputTokens: 5, OutputTokens: 5,
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, bucket := range buckets {
		segments, _ := bucket["segments"].([]any)
		for _, raw := range segments {
			segment, _ := raw.(map[string]any)
			if requests, _ := segment["requests"].(float64); requests != 2 {
				t.Fatalf("segment requests = %v, want 2", segment["requests"])
			}
		}
	}
}
