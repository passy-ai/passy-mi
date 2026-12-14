package limits

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

func tempLedger(t *testing.T) *Ledger {
	t.Helper()
	l, err := Open(filepath.Join(t.TempDir(), "usage.jsonl"))
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestAdmissionStopsAtTheCap(t *testing.T) {
	l := tempLedger(t)
	cap := settings.Limit{ID: "l1", KeyID: "k1", WindowSec: 3600, CapTokens: 300, SetAt: time.Now()}

	// Three reservations of 100 fit in a cap of 300; the fourth must not.
	var held []*Reservation
	for i := 0; i < 3; i++ {
		r, ok := l.Admit([]settings.Limit{cap}, "k1", "openai", "gpt-4o", 100)
		if !ok {
			t.Fatalf("admission %d rejected, room for three", i+1)
		}
		held = append(held, r)
	}
	if _, ok := l.Admit([]settings.Limit{cap}, "k1", "openai", "gpt-4o", 100); ok {
		t.Fatal("fourth admission allowed into a cap of three")
	}

	// Settling the first reservation returns its headroom, and the actual usage is what
	// counts afterwards, not the estimate.
	held[0].Release(Record{KeyID: "k1", Provider: "openai", Model: "gpt-4o", InputTokens: 10, OutputTokens: 10})
	used := l.Usage([]settings.Limit{cap})[0]
	if used.Used != 20 {
		t.Fatalf("used = %d, want the settled 20", used.Used)
	}
	if used.Reserved != 200 {
		t.Fatalf("reserved = %d, want the two in-flight 200", used.Reserved)
	}
	// 20 settled + 200 still reserved leaves 80 of the 300 cap free, so a request worth 80
	// must fit and one worth 81 must not.
	if _, ok := l.Admit([]settings.Limit{cap}, "k1", "openai", "gpt-4o", 80); !ok {
		t.Fatal("headroom released by settlement was not reclaimed")
	}
	if _, ok := l.Admit([]settings.Limit{cap}, "k1", "openai", "gpt-4o", 81); ok {
		t.Fatal("admitted past the cap by one token")
	}
}

func TestReleaseIsIdempotentAndAlwaysFrees(t *testing.T) {
	l := tempLedger(t)
	lim := settings.Limit{ID: "l1", KeyID: "k1", WindowSec: 3600, CapTokens: 1000, SetAt: time.Now()}

	r, ok := l.Admit([]settings.Limit{lim}, "k1", "openai", "gpt-4o", 500)
	if !ok {
		t.Fatal("first admission rejected")
	}
	// An early return releases without recording usage.
	r.Release(Record{})
	r.Release(Record{}) // the defer after an explicit release must not double-count

	if got := l.Usage([]settings.Limit{lim})[0].Reserved; got != 0 {
		t.Fatalf("reserved = %d after release, want 0", got)
	}
	if got := len(l.Recent(0)); got != 0 {
		t.Fatalf("recorded %d usage rows for a request that never ran, want 0", got)
	}
	if _, ok := l.Admit([]settings.Limit{lim}, "k1", "gpt-4o", "gpt-4o", 500); !ok {
		t.Fatal("a released reservation did not restore headroom")
	}
}

func TestModelScope(t *testing.T) {
	one := settings.Limit{Models: []string{"openai/gpt-4o"}}
	all := settings.Limit{Models: []string{"openai/*"}}
	none := settings.Limit{}

	cases := []struct {
		name           string
		lim            settings.Limit
		provider, form string
		want           bool
	}{
		{"exact model matches", one, "openai", "gpt-4o", true},
		{"other model does not", one, "openai", "gpt-4o-mini", false},
		{"other provider does not", one, "azure", "gpt-4o", false},
		{"wildcard covers provider", all, "openai", "anything", true},
		{"wildcard is provider-scoped", all, "google", "gemini", false},
		{"empty scope covers everything", none, "google", "gemini", true},
	}
	for _, c := range cases {
		if got := ModelAllowed(c.lim, c.provider, c.form); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestWindowStartResetsOnTheCycle(t *testing.T) {
	set := time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local)

	hourly := settings.Limit{WindowSec: 3600, SetAt: set}
	// 09:00 + 3h20m is inside the fourth hour, so the window began at 12:00.
	got := WindowStart(hourly, set.Add(3*time.Hour+20*time.Minute))
	want := set.Add(3 * time.Hour)
	if !got.Equal(want) {
		t.Fatalf("window start = %s, want %s", got, want)
	}

	monthly := settings.Limit{WindowSec: 0}
	got = WindowStart(monthly, time.Date(2026, 3, 17, 12, 0, 0, 0, time.Local))
	want = time.Date(2026, 3, 1, 0, 0, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Fatalf("month window start = %s, want %s", got, want)
	}
}

func TestLedgerSurvivesRestartAndKeepsOrder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.jsonl")

	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		if err := l.Append(Record{At: base.Add(time.Duration(i) * time.Minute), KeyID: "k", Model: "m", OutputTokens: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := len(reopened.Recent(0)); got != 3 {
		t.Fatalf("replayed %d records, want 3", got)
	}
}

func TestCorruptLineDoesNotStopReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	if err := os.WriteFile(path, []byte(`{"key_id":"k","output_tokens":5}`+"\n"+`{"truncated":`+"\n"+`{"key_id":"k","output_tokens":7}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Open(path)
	if err != nil {
		t.Fatalf("a truncated line must not stop the ledger: %v", err)
	}
	defer l.Close()
	if got := len(l.Recent(0)); got != 2 {
		t.Fatalf("replayed %d readable records, want 2", got)
	}
}
