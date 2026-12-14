package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/quota"
)

// blockingReader is a vendor that has not answered yet.
type blockingReader struct {
	release <-chan struct{}
	inner   *fakeReader
}

func (b *blockingReader) Windows() ([]quota.Window, error) {
	<-b.release
	return b.inner.Windows()
}

type fakeReader struct {
	windows []quota.Window
	err     error
	reads   int
}

func (f *fakeReader) Windows() ([]quota.Window, error) {
	f.reads++
	return f.windows, f.err
}

// Criterion: one signed-out CLI must not empty the page. Claude answers, Codex does not,
// and the response still carries Claude's windows.
func TestPlanReportsWhatAnsweredAndWhatDidNot(t *testing.T) {
	saved := newPlanReaders
	t.Cleanup(func() { newPlanReaders = saved })
	claude := &fakeReader{windows: []quota.Window{{
		Provider: "claude", Kind: "seven_day", Used: 62, Unit: quota.UnitPercent,
		ResetsAt: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC),
	}}}
	codex := &fakeReader{err: errors.New("codex: the CLI is not signed in")}
	newPlanReaders = func() []planReader {
		return []planReader{{name: "claude", reader: claude}, {name: "codex", reader: codex}}
	}

	srv := New(Config{})
	// The read happens behind the cache now, so this is the half that talks to the vendors.
	srv.refreshPlan()
	recorder := httptest.NewRecorder()
	srv.plan(recorder, httptest.NewRequest(http.MethodGet, "/v1/usage/plan", nil))

	var payload struct {
		Providers []struct {
			Provider string         `json:"provider"`
			Error    string         `json:"error"`
			Windows  []quota.Window `json:"windows"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("%s: %v", recorder.Body.String(), err)
	}
	if len(payload.Providers) != 2 {
		t.Fatalf("providers = %d, want 2", len(payload.Providers))
	}
	if payload.Providers[0].Provider != "claude" || len(payload.Providers[0].Windows) != 1 {
		t.Fatalf("claude row = %+v", payload.Providers[0])
	}
	if payload.Providers[0].Windows[0].Kind != "seven_day" {
		t.Fatalf("window kind = %q", payload.Providers[0].Windows[0].Kind)
	}
	if payload.Providers[1].Error == "" {
		t.Fatal("the failed provider reported no error")
	}
}

// Criterion: a panel render must not read a vendor — and on macOS prompt for a Keychain
// item — on every call. The second read inside the minute is served from the cache.
func TestPlanWindowsAreReusedWithinTheMinute(t *testing.T) {
	saved := newPlanReaders
	t.Cleanup(func() { newPlanReaders = saved })
	reader := &fakeReader{windows: []quota.Window{{Provider: "claude", Kind: "five_hour", Used: 10, Unit: quota.UnitPercent}}}
	newPlanReaders = func() []planReader { return []planReader{{name: "claude", reader: reader}} }

	srv := New(Config{})
	srv.refreshPlan()
	srv.planWindows()
	srv.planWindows()
	if reader.reads != 1 {
		t.Fatalf("reads = %d, want 1 inside the TTL", reader.reads)
	}
}

// Criterion: a slow vendor costs nobody their first frame. The answer is the cache, and a
// stale cache starts exactly one background read — asking four vendors on every poll while one
// of them is mid-flight is the stampede this prevents.
func TestAPlanReadNeverHoldsUpTheAnswer(t *testing.T) {
	saved := newPlanReaders
	t.Cleanup(func() { newPlanReaders = saved })
	release := make(chan struct{})
	reader := &blockingReader{release: release, inner: &fakeReader{
		windows: []quota.Window{{Provider: "claude", Kind: "five_hour", Used: 10, Unit: quota.UnitPercent}},
	}}
	newPlanReaders = func() []planReader { return []planReader{{name: "claude", reader: reader}} }

	srv := New(Config{})
	answered := make(chan planPayload, 1)
	go func() { answered <- srv.planWindows() }()

	select {
	case payload := <-answered:
		// An empty answer on a cold cache: the panel keeps the plan it cached on disk and
		// says "not reported yet" rather than waiting.
		if len(payload.Providers) != 0 {
			t.Fatalf("providers = %d before the vendor answered", len(payload.Providers))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("planWindows waited for a vendor")
	}

	// A second call while the read is in flight starts nothing.
	srv.planWindows()
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		srv.planCache.mu.Lock()
		done := !srv.planCache.refreshing && len(srv.planCache.payload.Providers) > 0
		srv.planCache.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := srv.planWindows(); len(got.Providers) != 1 {
		t.Fatalf("providers = %d after the refresh landed", len(got.Providers))
	}
	if reader.inner.reads != 1 {
		t.Fatalf("reads = %d, want the single flight", reader.inner.reads)
	}
}
