package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/limits"
)

type usageAnswer struct {
	Summary struct {
		Requests    int64   `json:"requests"`
		TotalTokens int64   `json:"total_tokens"`
		Cost        float64 `json:"cost"`
	} `json:"summary"`
	ByModel []map[string]any `json:"by_model"`
	ByKey   []struct {
		KeyID    string  `json:"key_id"`
		CardID   string  `json:"card_id"`
		Provider string  `json:"provider"`
		Model    string  `json:"model"`
		Tokens   int64   `json:"tokens"`
		Requests int64   `json:"requests"`
		Cost     float64 `json:"cost"`
		Days     []struct {
			Day      string  `json:"day"`
			Tokens   int64   `json:"tokens"`
			Requests int64   `json:"requests"`
			Cost     float64 `json:"cost"`
		} `json:"days"`
	} `json:"by_key"`
}

func usageFor(t *testing.T, path string, appends func(*limits.Ledger)) usageAnswer {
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
	recorder := httptest.NewRecorder()
	srv.usage(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, recorder.Code, recorder.Body.String())
	}
	var answer usageAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return answer
}

// Criterion: the ring divides a complete ledger. The panel used to sum the newest forty rows,
// so an all-time ring described whatever those happened to be. The aggregate is per credential,
// card and model, and carries its days so any window is a cut of the whole.
func TestSpendIsAggregatedByKeyAndDayOverTheWholeRange(t *testing.T) {
	now := time.Now()
	answer := usageFor(t, "/v1/usage?range=all", func(ledger *limits.Ledger) {
		// Two credentials, two models, two days: nothing here can be inferred from a sample.
		rows := []limits.Record{
			{At: now.Add(-1 * time.Hour), KeyID: "k1", CardID: "c1", Provider: "custom",
				Model: "deepseek/v4", InputTokens: 100, OutputTokens: 10},
			// Thirty hours back, so the same credential lands on two days whatever the clock
			// says when this runs.
			{At: now.Add(-30 * time.Hour), KeyID: "k1", CardID: "c1", Provider: "custom",
				Model: "deepseek/v4", InputTokens: 50, OutputTokens: 5},
			{At: now.Add(-26 * time.Hour), KeyID: "k2", CardID: "c2", Provider: "commandcode",
				Model: "glm/5", InputTokens: 7, OutputTokens: 3},
		}
		for _, row := range rows {
			if err := ledger.Append(row); err != nil {
				t.Fatal(err)
			}
		}
	})

	if answer.Summary.Requests != 3 {
		t.Fatalf("summary requests = %d, want 3", answer.Summary.Requests)
	}
	if len(answer.ByKey) != 2 {
		t.Fatalf("by_key = %d rows, want one per credential and model", len(answer.ByKey))
	}
	// Sorted by volume, so the two-request credential is first.
	first := answer.ByKey[0]
	if first.KeyID != "k1" || first.CardID != "c1" || first.Requests != 2 || first.Tokens != 165 {
		t.Fatalf("first = %+v, want k1/c1 with two requests and 165 tokens", first)
	}
	// The same credential on two days is two day rows, which is what makes a chip exact.
	if len(first.Days) != 2 {
		t.Fatalf("days = %d, want the two days this credential spent on", len(first.Days))
	}
	var tokens int64
	var requests int64
	for _, day := range first.Days {
		tokens += day.Tokens
		requests += day.Requests
	}
	if tokens != first.Tokens || requests != first.Requests {
		t.Fatalf("days sum to %d tokens / %d requests, but the entry says %d / %d",
			tokens, requests, first.Tokens, first.Requests)
	}
}

// Criterion: a list says which it is. Forty rows under a strip reading "319 requests" is the
// page contradicting itself, so the answer carries the range's own count.
func TestTheRowListSaysHowManyRowsTheRangeHolds(t *testing.T) {
	now := time.Now()
	ledger, err := limits.Open(t.TempDir() + "/usage.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	for i := 0; i < 12; i++ {
		if err := ledger.Append(limits.Record{
			At: now.Add(-time.Duration(i) * time.Minute), Provider: "p", Model: "m",
			InputTokens: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(Config{Ledger: ledger})
	recorder := httptest.NewRecorder()
	srv.activity(recorder, httptest.NewRequest(http.MethodGet, "/v1/usage/activity?range=1d&limit=5", nil))

	var answer struct {
		Data      []map[string]any `json:"data"`
		Total     int              `json:"total"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: %v", recorder.Body.String(), err)
	}
	if len(answer.Data) != 5 || answer.Total != 12 || !answer.Truncated {
		t.Fatalf("data = %d total = %d truncated = %v, want 5 of 12 and a flag",
			len(answer.Data), answer.Total, answer.Truncated)
	}
}
