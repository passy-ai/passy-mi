package otlp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/store"
)

// Criterion: every span is kept locally, so the answer to "what happened last Tuesday" does
// not depend on a collector still existing.
func TestEverySpanIsKeptLocally(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	log := NewLog(path)

	span := spanWithCard("work")
	log.Append([]Span{span})

	row := log.Recent(10)
	if len(row) != 1 {
		t.Fatalf("history = %d, want 1", len(row))
	}
	if row[0]["card_id"] != "work" {
		t.Fatalf("card = %v", row[0]["card_id"])
	}
	if row[0]["trace_id"] != span.TraceID {
		t.Fatalf("trace = %v", row[0]["trace_id"])
	}
	attrs, ok := row[0]["attrs"].(map[string]any)
	if !ok || attrs["gen_ai.request.model"] != "gpt-4o" {
		t.Fatalf("attrs = %v", row[0]["attrs"])
	}

	// The file holds a secret's worth of traffic, so it is not world-readable.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		t.Fatalf("mode = %v, want owner-only", mode)
	}
}

// Criterion: no window means nothing is deleted. "All time" is a promise the person chose,
// and the old 20,000-span cap quietly broke it.
func TestAllTimeKeepsEverySpan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	log := NewLog(path)

	for i := 0; i < 50; i++ {
		log.Append([]Span{spanWithCard("card")})
	}

	if rows := log.Recent(200); len(rows) != 50 {
		t.Fatalf("history = %d, want 50", len(rows))
	}
}

// Criterion: a window is the only bound, and it applies to the database on every append
// rather than once at boot. A run that has been up for a month must prune as it goes,
// otherwise "30 days" means "30 days, or until the next restart".
func TestTheWindowPrunesWhileRunning(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "passy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	log := NewLog(filepath.Join(t.TempDir(), "traces.jsonl"))
	log.UseDB(db)
	log.SetRetention(1)

	old := spanWithCard("card")
	old.Start = time.Now().Add(-48 * time.Hour)
	old.End = old.Start.Add(time.Second)
	log.Append([]Span{old})

	fresh := spanWithCard("card")
	fresh.Start = time.Now()
	fresh.End = fresh.Start.Add(time.Second)
	log.Append([]Span{fresh})

	rows := log.Recent(10)
	if len(rows) != 1 {
		t.Fatalf("history = %d, want 1: %v", len(rows), rows)
	}
	if got := rows[0]["card_id"]; got != "card" {
		t.Fatalf("kept row = %v", got)
	}
	if start, _ := rows[0]["start"].(string); !strings.HasPrefix(start, time.Now().Format("2006-01-02")) {
		t.Fatalf("kept the old span: %v", start)
	}
}

// Criterion: a first run has no history and says so by being empty, not by failing.
func TestAMissingHistoryReadsAsEmpty(t *testing.T) {
	log := NewLog(filepath.Join(t.TempDir(), "nothing-here.jsonl"))
	if rows := log.Recent(10); len(rows) != 0 {
		t.Fatalf("rows = %v", rows)
	}
	var nilLog *Log
	if rows := nilLog.Recent(10); rows != nil {
		t.Fatalf("nil log rows = %v", rows)
	}
	nilLog.Append([]Span{spanWithCard("x")}) // must not panic
}

// Criterion: Recent returns the newest spans in order, so a panel showing "latest first"
// does not have to guess how the file is sorted.
func TestRecentKeepsTheNewestInOrder(t *testing.T) {
	log := NewLog(filepath.Join(t.TempDir(), "traces.jsonl"))
	for i := 0; i < 5; i++ {
		c := completion()
		c.RequestModel = "model-" + string(rune('a'+i))
		traceID, spanID := NewIDs()
		log.Append([]Span{BuildSpan(c, traceID, spanID, false)})
		time.Sleep(time.Millisecond)
	}

	rows := log.Recent(3)
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	if got := rows[2]["attrs"].(map[string]any)["gen_ai.request.model"]; got != "model-e" {
		t.Fatalf("newest = %v", got)
	}
	if got := rows[0]["attrs"].(map[string]any)["gen_ai.request.model"]; got != "model-c" {
		t.Fatalf("oldest of three = %v", got)
	}
}
