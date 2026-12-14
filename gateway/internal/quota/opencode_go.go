package quota

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// openCodeDBPath is OpenCode's own database. It is read, never written: it is the CLI's, and
// opening it read-only keeps a reader from locking a session that is mid-request.
func openCodeDBPath() string {
	return configPath(".local", "share", "opencode", "opencode.db")
}

// OpenCodeWindow is the span of one of the plan's three windows.
//
// These are the spans OpenCode Go itself enforces, not a guess: five hours for the rolling
// session, a calendar week, and a month. The vendor does not publish them as an API, so they are
// the arithmetic the CLI's own quota page applies to the same local rows.
type OpenCodeWindow struct {
	Kind string
	Span time.Duration
}

const (
	// OpenCodeSessionUSD, OpenCodeWeeklyUSD and OpenCodeMonthlyUSD are the allowance each
	// window draws on, as OpenCode Go states it on the plan page.
	//
	// They are written down here, once, because they are the only part of this reader that
	// cannot be read from the machine: the database holds what was spent and when, and nothing
	// says what the cap was. Nobody should adjust these to make a bar look a particular way.
	OpenCodeSessionUSD = 12.0
	OpenCodeWeeklyUSD  = 30.0
	OpenCodeMonthlyUSD = 60.0
)

// OpenCodeGoReader reads an OpenCode Go plan from OpenCode's own database.
//
// OpenCode Go has no usage API: every route under the inference base answers 404 for a usage
// question, and the plan's remaining allowance is not an endpoint at all. What the machine does
// have is the CLI's own record of every message it sent, with the cost of each, which is what
// OpenCode's quota page totals. So this reader sums that table over the plan's own windows.
//
// The consequence is worth stating plainly, because it shows on the page: a window that has seen
// no traffic since it started reads 0%, not "unknown". That is correct — nothing has been spent
// on this machine in that window — and it is why a plan whose last request was days ago shows a
// session and a week at 0 and a month with a real figure.
type OpenCodeGoReader struct {
	DBPath string
	Now    func() time.Time
}

// NewOpenCodeGoReader reads the OpenCode database in the user's home directory.
func NewOpenCodeGoReader() *OpenCodeGoReader {
	return &OpenCodeGoReader{DBPath: openCodeDBPath(), Now: time.Now}
}

func (r *OpenCodeGoReader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// openCodeRow is one assistant message's cost, and when it was sent.
type openCodeRow struct {
	CreatedMs float64
	Cost      float64
}

// openCodeRowsSQL is upstream's query, kept verbatim in shape: the cost of every assistant
// message this machine sent through the opencode-go provider. `time_created` is read as a
// fallback because older rows carry the stamp outside the JSON document.
const openCodeRowsSQL = `
SELECT
  CAST(COALESCE(json_extract(data, '$.time.created'), time_created) AS INTEGER) AS createdMs,
  CAST(json_extract(data, '$.cost') AS REAL) AS cost
FROM message
WHERE json_valid(data)
  AND json_extract(data, '$.providerID') = 'opencode-go'
  AND json_extract(data, '$.role') = 'assistant'
  AND json_type(data, '$.cost') IN ('integer', 'real')`

// Windows reads the plan's three windows.
func (r *OpenCodeGoReader) Windows() ([]Window, error) {
	path := r.DBPath
	if path == "" {
		path = openCodeDBPath()
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("opencode-go: %s not found; OpenCode has not run on this machine", path)
		}
		return nil, fmt.Errorf("opencode-go: %w", err)
	}
	rows, err := readOpenCodeRows(path)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("opencode-go: no opencode-go messages in OpenCode's database")
	}
	now := r.now()
	sessionStart := float64(now.Add(-5 * time.Hour).UnixMilli())
	weekStart, weekEnd := utcWeekBounds(now)

	var sessionSpent, weekSpent float64
	for _, row := range rows {
		if row.CreatedMs >= sessionStart {
			sessionSpent += row.Cost
		}
		if row.CreatedMs >= float64(weekStart.UnixMilli()) && row.CreatedMs < float64(weekEnd.UnixMilli()) {
			weekSpent += row.Cost
		}
	}

	// The session's reset is the end of its own rolling span, which is when its oldest row
	// falls out. With nothing spent the window is at its start, so it resets five hours out.
	sessionReset := now.Add(5 * time.Hour)
	for _, row := range rows {
		if row.CreatedMs >= sessionStart {
			if at := time.UnixMilli(int64(row.CreatedMs)).Add(5 * time.Hour); at.Before(sessionReset) {
				sessionReset = at
			}
		}
	}

	build := func(kind string, spent, cap float64, resetsAt time.Time) Window {
		return Window{
			Provider: "opencode-go",
			Kind:     kind,
			Span:     spanForKind(kind),
			Used:     roundPercent(spent / cap * 100),
			Limit:    100,
			Unit:     UnitPercent,
			ResetsAt: resetsAt,
			Provenance: Provenance{
				// The rows are the CLI's own record rather than the vendor's quota endpoint, so
				// this is a ledger reading. It is live in the sense that it is exact for this
				// machine, and it is silent about spend from any other machine, which the panel
				// says beside the figure.
				Source:     SourceLedger,
				Confidence: Live,
				AsOf:       now,
			},
		}
	}
	// Two windows, not three.
	//
	// The month was a third window here, and the panel already draws a month on every
	// subscription row: its own line, from the gateway's ledger. So OpenCode Go showed
	// "Monthly" and "Month" one under the other, with two different reset dates because the
	// reader anchors its month to the plan's first row while the panel's line is thirty days.
	// Command Code, which sells the same shape of plan, returns session and week and lets the
	// row's own month be the month. This does the same.
	return []Window{
		build("five_hour", sessionSpent, OpenCodeSessionUSD, sessionReset),
		build("seven_day", weekSpent, OpenCodeWeeklyUSD, weekEnd),
	}, nil
}

// readOpenCodeRows opens the database read-only and reads the cost rows.
//
// Read-only is not politeness: mode=ro means a reader cannot create a WAL, cannot checkpoint, and
// cannot leave the CLI's own database in a state it did not choose. immutable is deliberately not
// set, because a live database does have a WAL and ignoring it would miss the newest rows.
func readOpenCodeRows(path string) ([]openCodeRow, error) {
	dsn := "file:" + url.PathEscape(path) + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opencode-go: %w", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("opencode-go: open %s: %w", filepath.Base(path), err)
	}
	result, err := db.Query(openCodeRowsSQL)
	if err != nil {
		return nil, fmt.Errorf("opencode-go: query: %w", err)
	}
	defer result.Close()
	var rows []openCodeRow
	for result.Next() {
		var created sql.NullInt64
		var cost sql.NullFloat64
		if err := result.Scan(&created, &cost); err != nil {
			return nil, fmt.Errorf("opencode-go: scan: %w", err)
		}
		if !created.Valid || !cost.Valid {
			continue
		}
		rows = append(rows, openCodeRow{CreatedMs: float64(created.Int64), Cost: cost.Float64})
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("opencode-go: rows: %w", err)
	}
	return rows, nil
}

// utcWeekBounds is the calendar week OpenCode Go's weekly window uses: Monday at midnight UTC,
// seven days long. It is computed from the calendar rather than as "now minus seven days",
// because a window that slides with the clock would never show a reset.
func utcWeekBounds(now time.Time) (time.Time, time.Time) {
	utc := now.UTC()
	midnight := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	// Go counts Sunday as 0; the ISO week starts on Monday.
	offset := (int(midnight.Weekday()) + 6) % 7
	start := midnight.AddDate(0, 0, -offset)
	return start, start.AddDate(0, 0, 7)
}

// anchoredMonthBounds is the month that contains now, starting on the anchor's day-of-month.
//
// A month that starts on the 15th ends on the 15th. When the anchor's day does not exist in a
// month (the 31st, in a 30-day month), the boundary is that month's last day.
func anchoredMonthBounds(now time.Time, anchorMs float64) (time.Time, time.Time) {
	anchor := time.UnixMilli(int64(anchorMs)).UTC()
	if anchorMs <= 0 {
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	}
	start := anchoredMonth(now.Year(), now.Month(), anchor)
	if start.After(now) {
		start = anchoredMonth(now.Year(), now.Month()-1, anchor)
	}
	next := start.AddDate(0, 1, 0)
	return start, anchoredMonth(next.Year(), next.Month(), anchor)
}

// anchoredMonth is the anchor's day-of-month in one particular month.
func anchoredMonth(year int, month time.Month, anchor time.Time) time.Time {
	// Normalise a month outside 1..12, so AddDate's own arithmetic is not relied on here.
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	day := anchor.Day()
	if last := daysIn(first.Year(), first.Month()); day > last {
		day = last
	}
	return time.Date(first.Year(), first.Month(), day, anchor.Hour(), anchor.Minute(), anchor.Second(), 0, time.UTC)
}

func daysIn(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// openCodeHasRows reports whether the database is present and holds any opencode-go message.
// It is how the panel tells "not used on this machine" apart from "used, and here is the plan".
func openCodeHasRows(path string) bool {
	if path == "" {
		path = openCodeDBPath()
	}
	if _, err := os.Stat(path); err != nil {
		return false
	}
	rows, err := readOpenCodeRows(path)
	return err == nil && len(rows) > 0
}
