package otlp

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/store"
)

// Log is the local copy of every span this gateway produced.
//
// It exists because a collector is somebody else's decision: an endpoint can go away, a
// project can be deleted, a team can change tools, and a trace that was only ever sent
// somewhere is then simply gone. Keeping the spans here means the answer to "what did my
// agents do last Tuesday" does not depend on a service that is still running — and that the
// history can be exported to a new collector later without asking the old one.
//
// Append-only JSON Lines, one span per line: readable with `jq`, importable by anything,
// and cheap to write once per batch.
//
// How much is kept is the person's decision, not this file's: the retention window in the
// document is the only bound. There used to be a second one here, a hard 20,000-span count
// that dropped the older half of the history every time it was reached. It was invisible:
// "All time" still lost spans, and a 30-day window still cut at whatever 20,000 came to. A
// cap nobody chose is data loss, so the window is now the whole rule — no window means
// nothing is deleted for age, and a window is applied on every append rather than at boot.
type Log struct {
	path string
	// db, when set, is where the spans actually live: the file becomes the import source
	// rather than the store.
	db *store.DB

	mu sync.Mutex
	// keep is the age past which a span is dropped, zero for "keep everything". Set from the
	// document at startup and whenever the panel changes it.
	keep time.Duration
}

// NewLog opens the span log at path, creating the directory's file lazily on first append.
func NewLog(path string) *Log {
	return &Log{path: path}
}

// UseDB points the span log at the database, and reports nothing: an exporter that cannot
// open its database still exports, it just keeps a shorter history.
func (l *Log) UseDB(db *store.DB) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.db = db
}

// SetRetention drops everything older than the window, now or on the next append. Zero
// keeps all of it.
func (l *Log) SetRetention(days int) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if days <= 0 {
		l.keep = 0
		return
	}
	l.keep = time.Duration(days) * 24 * time.Hour
	if l.db != nil {
		_, _ = l.db.PruneSpans(time.Now().Add(-l.keep))
		return
	}
	l.pruneLocked(time.Now().Add(-l.keep))
}

// Path is where the log lives, for the panel to show and for a person to find.
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// spanLine is what one span looks like on disk: the fields a person reads, plus the
// attributes as a map so a model or a card name can be grepped without parsing OTLP.
type spanLine struct {
	TraceID   string         `json:"trace_id"`
	SpanID    string         `json:"span_id"`
	Name      string         `json:"name"`
	Start     time.Time      `json:"start"`
	End       time.Time      `json:"end"`
	Status    int            `json:"status"`
	ErrorType string         `json:"error_type,omitempty"`
	CardID    string         `json:"card_id,omitempty"`
	Attrs     map[string]any `json:"attrs,omitempty"`
}

// Append writes a batch. It is called from the delivery goroutine, never from a request, so
// a slow disk delays an export rather than a completion.
func (l *Log) Append(spans []Span) {
	if l == nil || l.path == "" || len(spans) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.db != nil {
		batch := make([]store.Span, 0, len(spans))
		for _, span := range spans {
			attrs := make(map[string]any, len(span.Attrs))
			for _, attr := range span.Attrs {
				attrs[attr.Key] = attr.Val
			}
			row, err := json.Marshal(spanLine{
				TraceID: span.TraceID, SpanID: span.SpanID, Name: span.Name,
				Start: span.Start, End: span.End, Status: span.Status,
				ErrorType: span.ErrorType, CardID: span.CardID, Attrs: attrs,
			})
			if err != nil {
				continue
			}
			var parsed map[string]any
			if json.Unmarshal(row, &parsed) != nil {
				continue
			}
			batch = append(batch, store.Span{
				At: span.Start, TraceID: span.TraceID, SpanID: span.SpanID,
				Name: span.Name, CardID: span.CardID, Row: parsed,
			})
		}
		_ = l.db.AppendSpans(batch)
		// The window is applied after the write, on the indexed `at` column, so a run that has
		// been up for a week is as current as one that just started. Nothing is deleted when
		// no window is set.
		if l.keep > 0 {
			_, _ = l.db.PruneSpans(time.Now().Add(-l.keep))
		}
		return
	}

	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return // a full disk must not break the export that follows
	}
	writer := bufio.NewWriter(file)
	for _, span := range spans {
		attrs := make(map[string]any, len(span.Attrs))
		for _, attr := range span.Attrs {
			attrs[attr.Key] = attr.Val
		}
		line, err := json.Marshal(spanLine{
			TraceID:   span.TraceID,
			SpanID:    span.SpanID,
			Name:      span.Name,
			Start:     span.Start,
			End:       span.End,
			Status:    span.Status,
			ErrorType: span.ErrorType,
			CardID:    span.CardID,
			Attrs:     attrs,
		})
		if err != nil {
			continue
		}
		_, _ = writer.Write(line)
		_ = writer.WriteByte('\n')
	}
	_ = writer.Flush()
	_ = file.Close()

	// The same rule for the file fallback: age only. There is no count bound to apply, so a
	// person who chose "All time" gets all of it.
	if l.keep > 0 {
		l.pruneLocked(time.Now().Add(-l.keep))
	}
}

// pruneLocked drops every span that started before cutoff. A line that cannot be parsed is
// kept: this is the log of what happened, and an unreadable line is evidence too.
func (l *Log) pruneLocked(cutoff time.Time) {
	file, err := os.Open(l.path)
	if err != nil {
		return
	}
	var kept strings.Builder
	removed := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		var row spanLine
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.Start.IsZero() {
			kept.WriteString(line)
			kept.WriteByte('\n')
			continue
		}
		if row.Start.Before(cutoff) {
			removed++
			continue
		}
		kept.WriteString(line)
		kept.WriteByte('\n')
	}
	_ = file.Close()
	if removed == 0 {
		return
	}
	temporary := l.path + ".tmp"
	if err := os.WriteFile(temporary, []byte(kept.String()), 0o600); err != nil {
		return
	}
	_ = os.Rename(temporary, l.path)
}

// Recent returns up to limit of the newest spans, newest last. A missing or unreadable log
// is an empty history, not an error: the panel asks this on every visit and a first-run app
// has nothing to show yet.
func (l *Log) Recent(limit int) []map[string]any {
	if l == nil || l.path == "" || limit <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.db != nil {
		return l.db.RecentSpans(limit)
	}

	file, err := os.Open(l.path)
	if err != nil {
		return nil
	}
	defer file.Close()

	history := make([]string, 0, limit)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		history = append(history, line)
		if len(history) > limit {
			history = history[1:]
		}
	}

	out := make([]map[string]any, 0, len(history))
	for _, line := range history {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		out = append(out, row)
	}
	return out
}
