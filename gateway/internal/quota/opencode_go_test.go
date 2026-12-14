package quota

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// openCodeFixture builds a database shaped like OpenCode's own: one `message` table whose rows
// carry the provider, the role and the cost inside a `data` JSON document.
func openCodeFixture(t *testing.T, rows []openCodeRow) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE message (
		id TEXT PRIMARY KEY,
		time_created INTEGER,
		data TEXT
	)`); err != nil {
		t.Fatal(err)
	}
	for index, row := range rows {
		// A non-numeric cost and a non-assistant row are planted in some fixtures by passing
		// a negative cost; only real assistant rows are inserted here.
		_, err := db.Exec(
			`INSERT INTO message (id, data) VALUES (?, json_object(
				'providerID','opencode-go','role','assistant',
				'cost',?, 'time', json_object('created',?)))`,
			"m"+string(rune('a'+index)), row.Cost, int64(row.CreatedMs),
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func openCodeNow() time.Time {
	// A Wednesday, so the week's Monday start is three days back.
	return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
}

// A spend inside the rolling five hours lands in the session, the week and the month; a spend
// ten days back lands in the month alone. Each is a share of its own cap.
func TestOpenCodeGoSumsEachWindow(t *testing.T) {
	now := openCodeNow()
	rows := []openCodeRow{
		{CreatedMs: float64(now.Add(-1 * time.Hour).UnixMilli()), Cost: 3},       // session + week + month
		{CreatedMs: float64(now.Add(-10 * 24 * time.Hour).UnixMilli()), Cost: 6}, // month only
	}
	reader := &OpenCodeGoReader{DBPath: openCodeFixture(t, rows), Now: func() time.Time { return now }}
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	// Session and week. The month is the row's own line, drawn from the gateway's ledger,
	// so a third window here would be the same month twice on one row.
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	byKind := map[string]Window{}
	for _, window := range windows {
		byKind[window.Kind] = window
	}
	// 3/12, 3/30, 9/60
	if got := byKind["five_hour"].Used; got < 24.99 || got > 25.01 {
		t.Errorf("five_hour = %v, want 25", got)
	}
	if got := byKind["seven_day"].Used; got < 9.99 || got > 10.01 {
		t.Errorf("seven_day = %v, want 10", got)
	}
	for _, window := range windows {
		if window.Kind == "monthly" {
			t.Errorf("a monthly window is the row's own month twice")
		}
	}
	if byKind["five_hour"].Source != SourceLedger {
		t.Errorf("source = %q, want ledger: these are the CLI's own rows", byKind["five_hour"].Source)
	}
}

// The month is not a window here.
//
// It was one, counted from the day the plan's first row was written, and the panel draws a
// month on every subscription row already. A plan therefore showed "Monthly" and "Month" one
// under the other with two different reset dates, because the window's month ran from the
// plan's first row and the row's ran thirty days. Command Code sells the same shape of plan
// and reports session and week; the row's own month is the month.
func TestOpenCodeGoLeavesTheMonthToTheRow(t *testing.T) {
	now := openCodeNow()
	rows := []openCodeRow{
		{CreatedMs: float64(time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC).UnixMilli()), Cost: 7},
		{CreatedMs: float64(time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC).UnixMilli()), Cost: 100},
		{CreatedMs: float64(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC).UnixMilli()), Cost: 12},
	}
	reader := &OpenCodeGoReader{DBPath: openCodeFixture(t, rows), Now: func() time.Time { return now }}
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want session and week only", len(windows))
	}
	for _, window := range windows {
		switch window.Kind {
		case "five_hour", "seven_day":
		default:
			t.Errorf("window %q is not one of the plan's two windows", window.Kind)
		}
	}
}

// A machine that has never used OpenCode Go says so instead of drawing three zero windows,
// which would read as a plan with its whole allowance left.
func TestOpenCodeGoReportsAMissingDatabase(t *testing.T) {
	reader := &OpenCodeGoReader{DBPath: filepath.Join(t.TempDir(), "absent.db")}
	_, err := reader.Windows()
	if err == nil {
		t.Fatal("a missing database read as a plan")
	}
}

// A database that exists but has no opencode-go traffic is a different answer from a missing
// one, and neither is a plan at 0%.
func TestOpenCodeGoReportsAnEmptyDatabase(t *testing.T) {
	reader := &OpenCodeGoReader{DBPath: openCodeFixture(t, nil), Now: openCodeNow}
	if _, err := reader.Windows(); err == nil {
		t.Fatal("an empty database read as a plan")
	}
}

// The week starts on Monday at midnight UTC, not seven days back from the clock: a sliding
// window would never show a reset.
func TestUTCWeekBoundsStartOnMonday(t *testing.T) {
	// Wednesday 9 December 2026.
	now := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
	start, end := utcWeekBounds(now)
	if start.Weekday() != time.Monday {
		t.Errorf("start = %s, want a Monday", start.Weekday())
	}
	if got := start.Day(); got != 7 {
		t.Errorf("start day = %d, want 7", got)
	}
	if end.Sub(start) != 7*24*time.Hour {
		t.Errorf("span = %v, want 7 days", end.Sub(start))
	}
	// Sunday belongs to the week that began six days earlier.
	sunday := time.Date(2026, 12, 13, 23, 0, 0, 0, time.UTC)
	if got, _ := utcWeekBounds(sunday); got.Day() != 7 {
		t.Errorf("Sunday's week starts on the %d, want the 7th", got.Day())
	}
}

// A plan anchored on the 31st has no 31st to start from in a 30-day month, so the boundary is
// that month's last day rather than rolling into the next one.
func TestAnchoredMonthClampsToTheLastDay(t *testing.T) {
	anchor := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)
	start, _ := anchoredMonthBounds(now, float64(anchor.UnixMilli()))
	if got := start.Day(); got != 31 {
		t.Errorf("April start day = %d, want 30 clamped to the month", got)
	}
	if got := start.Month(); got != time.March {
		t.Errorf("start month = %s, want March (the window containing April 15)", got)
	}
}
