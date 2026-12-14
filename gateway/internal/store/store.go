// Package store is the gateway's database: one SQLite file holding the requests it
// served and the spans it produced.
//
// It exists because the history is not a cache of somebody else's service. The JSONL files
// this replaces were durable enough to survive a restart and useless for anything else:
// answering "what did I spend per day last month" parsed the whole file on every visit, a
// filter was a loop in Go, and the only way to keep the file bounded was to rewrite it.
// SQLite is bundled with the binary, needs no server on a user's Mac, and gives the same
// answer to those questions with an index.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// DB is the open database. One writer process: the gateway owns the file while it runs.
type DB struct {
	sql  *sql.DB
	path string
}

// Request is one completed completion, as the ledger records it.
type Request struct {
	At       time.Time
	KeyID    string
	CardID   string
	Provider string
	Agent    string
	// Session is the agent's own session id, sent on the headers it already sets. Empty when
	// the caller sent none, which is most callers.
	Session      string
	Model        string
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheWrite   int64
	Status       int
	Streamed     bool
	TraceID      string
	Estimated    bool
	// CostMicros is the API-equivalent price of this request's tokens, in millionths of a
	// dollar. Priced separates a known zero from an unknown price.
	CostMicros int64
	Priced     bool
}

// Span is one span, kept as the JSON the panel reads so a field added to a span does not
// need a migration before it can be shown.
type Span struct {
	At      time.Time
	TraceID string
	SpanID  string
	Name    string
	CardID  string
	Row     map[string]any
}

// Open opens or creates the database at path.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	handle, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite allows one writer, and a pool hides that behind locks that
	// surface as "database is locked" at the worst moment.
	handle.SetMaxOpenConns(1)
	if err := handle.Ping(); err != nil {
		handle.Close()
		return nil, err
	}
	db := &DB{sql: handle, path: path}
	if err := db.schema(); err != nil {
		handle.Close()
		return nil, err
	}
	// 0600, in a directory that is already 0700. The directory is the boundary, but a file
	// keeps its modes when it is copied out of it: into a backup, a sync folder, a support
	// bundle. This table is what the person asked their agents over the last year.
	//
	// SQLite gives a WAL and an SHM the same permissions as the database, so tightening the
	// database is what keeps the files it creates beside it tight too.
	_ = os.Chmod(path, 0o600)
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			_ = os.Chmod(path+suffix, 0o600)
		}
	}
	return db, nil
}

func (d *DB) schema() error {
	const statements = `
CREATE TABLE IF NOT EXISTS requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at TEXT NOT NULL,
  key_id TEXT NOT NULL DEFAULT '',
  card_id TEXT NOT NULL DEFAULT '',
  provider TEXT NOT NULL DEFAULT '',
  agent TEXT NOT NULL DEFAULT '',
  session TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  status INTEGER NOT NULL DEFAULT 0,
  streamed INTEGER NOT NULL DEFAULT 0,
  trace_id TEXT NOT NULL DEFAULT '',
  estimated INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  priced INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS requests_at ON requests(at);
CREATE INDEX IF NOT EXISTS requests_card_at ON requests(card_id, at);
CREATE INDEX IF NOT EXISTS requests_trace ON requests(trace_id);

CREATE TABLE IF NOT EXISTS spans (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at TEXT NOT NULL,
  trace_id TEXT NOT NULL DEFAULT '',
  span_id TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  card_id TEXT NOT NULL DEFAULT '',
  row TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS spans_at ON spans(at);
CREATE INDEX IF NOT EXISTS spans_trace ON spans(trace_id);
`
	if _, err := d.sql.Exec(statements); err != nil {
		return err
	}
	// An existing database predates the cost columns. A row written before the price existed is
	// left unpriced rather than backfilled: the price at the time is not the price now, and a
	// history rewritten from today's catalogue would be a fiction.
	for _, column := range []struct{ name, kind string }{
		{"cost_micros", "INTEGER NOT NULL DEFAULT 0"},
		{"priced", "INTEGER NOT NULL DEFAULT 0"},
		// Rows written before a session was read keep the empty default: the agent did not
		// send one to a build that could not store it, and inventing one would group requests
		// that were never grouped.
		{"session", "TEXT NOT NULL DEFAULT ''"},
	} {
		_, _ = d.sql.Exec("ALTER TABLE requests ADD COLUMN " + column.name + " " + column.kind)
	}
	return nil
}

// Close releases the file.
func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

// Path is where the database is, for the panel to show.
func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

const atFormat = time.RFC3339Nano

// AppendRequest stores one served request.
func (d *DB) AppendRequest(r Request) error {
	if d == nil {
		return nil
	}
	_, err := d.sql.Exec(
		`INSERT INTO requests (at, key_id, card_id, provider, agent, session, model, input_tokens,
		  output_tokens, cache_read_tokens, cache_write_tokens, status, streamed, trace_id, estimated,
		  cost_micros, priced)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.At.UTC().Format(atFormat), r.KeyID, r.CardID, r.Provider, r.Agent, r.Session, r.Model,
		r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite, r.Status,
		boolInt(r.Streamed), r.TraceID, boolInt(r.Estimated), r.CostMicros, boolInt(r.Priced),
	)
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// AppendSpans stores a batch in one transaction: a half-written batch would show traces
// that end in the middle of a request.
func (d *DB) AppendSpans(spans []Span) error {
	if d == nil || len(spans) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	statement, err := tx.Prepare(
		`INSERT INTO spans (at, trace_id, span_id, name, card_id, row) VALUES (?,?,?,?,?,?)`,
	)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer statement.Close()
	for _, span := range spans {
		body, err := json.Marshal(span.Row)
		if err != nil {
			continue
		}
		if _, err := statement.Exec(
			span.At.UTC().Format(atFormat), span.TraceID, span.SpanID, span.Name, span.CardID, string(body),
		); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// RecentSpans returns up to limit of the newest spans, newest last.
func (d *DB) RecentSpans(limit int) []map[string]any {
	if d == nil || limit <= 0 {
		return nil
	}
	rows, err := d.sql.Query(
		`SELECT row FROM spans ORDER BY id DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	out := make([]map[string]any, 0, limit)
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			continue
		}
		var row map[string]any
		if json.Unmarshal([]byte(body), &row) != nil {
			continue
		}
		out = append(out, row)
	}
	// Query is newest first; the panel wants them oldest first, as the file was written.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// AllSpans is the whole kept history, oldest first, for an export.
func (d *DB) AllSpans(limit int) []map[string]any {
	if d == nil {
		return nil
	}
	if limit <= 0 {
		limit = 100000
	}
	return d.RecentSpans(limit)
}

// CountsSpans is the export row's number: how many traces are kept.
func (d *DB) CountSpans() int64 {
	if d == nil {
		return 0
	}
	var count int64
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&count)
	return count
}

// PruneSpans drops spans older than cutoff and answers how many went.
func (d *DB) PruneSpans(cutoff time.Time) (int64, error) {
	if d == nil {
		return 0, nil
	}
	result, err := d.sql.Exec(`DELETE FROM spans WHERE at < ?`, cutoff.UTC().Format(atFormat))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// Requests returns every stored request, oldest first. The ledger indexes these in memory
// and answers the quota windows from that index, so this is paid once at startup rather
// than per query.
func (d *DB) Requests() []Request {
	if d == nil {
		return nil
	}
	rows, err := d.sql.Query(
		`SELECT at, key_id, card_id, provider, agent, session, model, input_tokens, output_tokens,
		        cache_read_tokens, cache_write_tokens, status, streamed, trace_id, estimated,
		        cost_micros, priced
		 FROM requests ORDER BY id`,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []Request
	for rows.Next() {
		var r Request
		var at string
		var streamed, estimated, priced int
		if err := rows.Scan(
			&at, &r.KeyID, &r.CardID, &r.Provider, &r.Agent, &r.Session, &r.Model, &r.InputTokens,
			&r.OutputTokens, &r.CacheRead, &r.CacheWrite, &r.Status, &streamed, &r.TraceID,
			&estimated, &r.CostMicros, &priced,
		); err != nil {
			continue
		}
		r.At, _ = time.Parse(atFormat, at)
		r.Streamed = streamed == 1
		r.Estimated = estimated == 1
		r.Priced = priced == 1
		out = append(out, r)
	}
	return out
}

// Counts answers how much is stored, for the first-run import decision.
func (d *DB) Counts() (requests, spans int64) {
	if d == nil {
		return 0, 0
	}
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&requests)
	_ = d.sql.QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&spans)
	return requests, spans
}

// ImportJSONL reads the files this database replaces, once, when the tables are empty.
// It answers how many rows it took so the caller can say so in its log.
func (d *DB) ImportJSONL(usagePath, spansPath string) (requests, spans int, err error) {
	storedRequests, storedSpans := d.Counts()
	if storedRequests > 0 || storedSpans > 0 {
		return 0, 0, nil
	}
	requests, err = d.importUsage(usagePath)
	if err != nil {
		return requests, 0, fmt.Errorf("importing %s: %w", usagePath, err)
	}
	spans, err = d.importSpans(spansPath)
	if err != nil {
		return requests, spans, fmt.Errorf("importing %s: %w", spansPath, err)
	}
	return requests, spans, nil
}

// importUsage copies usage.jsonl into the requests table.
func (d *DB) importUsage(path string) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer file.Close()

	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	statement, err := tx.Prepare(
		`INSERT INTO requests (at, key_id, card_id, provider, agent, session, model, input_tokens,
		  output_tokens, cache_read_tokens, cache_write_tokens, status, streamed, trace_id, estimated,
		  cost_micros, priced)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
	)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer statement.Close()

	taken := 0
	decoder := json.NewDecoder(file)
	for {
		var record struct {
			At           time.Time `json:"at"`
			KeyID        string    `json:"key_id"`
			CardID       string    `json:"card_id"`
			Provider     string    `json:"provider"`
			Agent        string    `json:"agent"`
			Session      string    `json:"session"`
			Model        string    `json:"model"`
			InputTokens  int64     `json:"input_tokens"`
			OutputTokens int64     `json:"output_tokens"`
			CacheRead    int64     `json:"cache_read_tokens"`
			CacheWrite   int64     `json:"cache_write_tokens"`
			Status       int       `json:"status"`
			Streamed     bool      `json:"streamed"`
			TraceID      string    `json:"trace_id"`
			Estimated    bool      `json:"estimated"`
			CostMicros   int64     `json:"cost_micros"`
			Priced       bool      `json:"priced"`
		}
		if err := decoder.Decode(&record); err != nil {
			break
		}
		if record.At.IsZero() {
			continue
		}
		if _, err := statement.Exec(
			record.At.UTC().Format(atFormat), record.KeyID, record.CardID, record.Provider,
			record.Agent, record.Session, record.Model, record.InputTokens, record.OutputTokens,
			record.CacheRead, record.CacheWrite, record.Status, boolInt(record.Streamed),
			record.TraceID, boolInt(record.Estimated), record.CostMicros, boolInt(record.Priced),
		); err != nil {
			tx.Rollback()
			return taken, err
		}
		taken++
	}
	return taken, tx.Commit()
}

// importSpans copies traces.jsonl into the spans table, keeping each line as its row.
func (d *DB) importSpans(path string) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer file.Close()

	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	statement, err := tx.Prepare(
		`INSERT INTO spans (at, trace_id, span_id, name, card_id, row) VALUES (?,?,?,?,?,?)`,
	)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer statement.Close()

	taken := 0
	decoder := json.NewDecoder(file)
	for {
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			break
		}
		at := parseAmong(row, "start", "time", "at")
		if at.IsZero() {
			continue
		}
		name, _ := row["name"].(string)
		trace, _ := row["trace_id"].(string)
		span, _ := row["span_id"].(string)
		card, _ := row["card_id"].(string)
		body, err := json.Marshal(row)
		if err != nil {
			continue
		}
		if _, err := statement.Exec(
			at.UTC().Format(atFormat), trace, span, name, card, string(body),
		); err != nil {
			tx.Rollback()
			return taken, err
		}
		taken++
	}
	return taken, tx.Commit()
}

// parseAmong reads the first of the given keys that holds a timestamp: the span file's own
// field names have moved once already, and an import that silently dropped every line
// because it looked for the wrong one would look like an empty history.
func parseAmong(row map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		value, ok := row[key].(string)
		if !ok || value == "" {
			continue
		}
		if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return parsed
		}
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}
