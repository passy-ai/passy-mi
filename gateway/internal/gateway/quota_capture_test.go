package gateway

import (
	"net/http"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/settings"
)

func TestQuotaSignalsKeepsOnlyLimitHeaders(t *testing.T) {
	header := http.Header{}
	header.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.42")
	header.Set("Anthropic-Ratelimit-Unified-5h-Reset", "2026-12-01T12:00:00Z")
	header.Set("Retry-After", "120")
	header.Set("X-Codex-Primary-Used-Percent", "17.5")
	header.Set("Content-Type", "application/json")

	signals := quotaSignals(header)
	want := map[string]bool{
		"anthropic-ratelimit-unified-5h-utilization": true,
		"anthropic-ratelimit-unified-5h-reset":       true,
		"retry-after":                                true,
		"x-codex-primary-used-percent":               true,
	}
	if len(signals) != len(want) {
		t.Fatalf("signals = %v, want %d entries", signals, len(want))
	}
	for name := range want {
		if _, ok := signals[name]; !ok {
			t.Fatalf("missing %q in %v", name, signals)
		}
	}
}

func TestQuotaWindowsFromUnifiedHeaders(t *testing.T) {
	server := &Server{}
	provider := settings.Provider{ID: "p1", Name: "Claude Code", Kind: "claude"}

	header := http.Header{}
	header.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.42")
	header.Set("Anthropic-Ratelimit-Unified-5h-Reset", "2026-12-01T12:00:00Z")
	header.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "85")
	server.observeQuota(provider, header)

	windows := server.quotaWindows(provider)
	if len(windows) != 2 {
		t.Fatalf("windows = %+v", windows)
	}
	byKind := map[string]float64{}
	var reset time.Time
	for _, window := range windows {
		byKind[window.Kind] = window.Used
		if window.Kind == "five_hour" {
			reset = window.ResetsAt
		}
	}
	if byKind["five_hour"] != 42 || byKind["seven_day"] != 85 {
		t.Fatalf("used = %v, want 42 and 85", byKind)
	}
	if reset.IsZero() {
		t.Fatalf("reset was not parsed from the header")
	}
}

func TestQuotaSnapshotSurvivesAResponseWithNoSignals(t *testing.T) {
	server := &Server{}
	provider := settings.Provider{ID: "p1", Kind: "claude"}

	header := http.Header{}
	header.Set("Retry-After", "30")
	server.observeQuota(provider, header)
	// A later response that says nothing about the plan must not erase what the last one said.
	server.observeQuota(provider, http.Header{"Content-Type": []string{"application/json"}})

	snapshot, ok := server.quotaFor(provider)
	if !ok || snapshot.Signals["retry-after"] != "30" {
		t.Fatalf("snapshot = %+v, ok = %v", snapshot, ok)
	}
}

func TestParseQuotaResetShapes(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if at := parseQuotaReset("2026-12-01T12:00:00Z", now); !at.Equal(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("rfc3339 reset = %v", at)
	}
	if at := parseQuotaReset("600", now); !at.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("seconds-from-now reset = %v", at)
	}
	if at := parseQuotaReset("1764580800", now); at.Unix() != 1764580800 {
		t.Fatalf("epoch reset = %v", at)
	}
	if at := parseQuotaReset("tomorrow-ish", now); !at.IsZero() {
		t.Fatalf("garbage reset = %v, want zero", at)
	}
}
