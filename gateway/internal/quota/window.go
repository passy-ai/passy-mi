// Package quota reads what a subscription plan has left, from the vendor that owns it.
//
// A vendor tells us one of four things: a share used, a count with a unit, a balance with
// no total, or nothing at all. A Window carries whichever one arrived, and Provenance says
// how much to trust it, because a stale reading and a live one must not look alike in the
// panel. Readers never invent a zero: a failed read leaves the last value in place and
// marks it stale, which is handled by the store, not here.
package quota

import (
	"math"
	"time"
)

// Unit is what a window counts.
type Unit string

const (
	UnitPercent  Unit = "percent"
	UnitTokens   Unit = "tokens"
	UnitRequests Unit = "requests"
)

// Source says where a number came from: the vendor's own quota endpoint, a response
// header on a request we were already making, our own ledger, or nothing.
type Source string

const (
	SourceVendor  Source = "vendor"
	SourceHeader  Source = "header"
	SourceLedger  Source = "ledger"
	SourceUnknown Source = "unknown"
)

// Confidence says how much the number can be trusted right now.
type Confidence string

const (
	Live      Confidence = "live"
	Stale     Confidence = "stale"
	Estimated Confidence = "estimated"
	Unknown   Confidence = "unknown"
)

// Provenance travels with every Window, including through the HTTP API.
type Provenance struct {
	Source     Source     `json:"source"`
	Confidence Confidence `json:"confidence"`
	AsOf       time.Time  `json:"as_of"`
}

// Window is one allowance, as one account reports it.
//
// Kind is the vendor's own window name where it has one ("primary", "secondary",
// "five_hour", "seven_day"), so a panel can label a window without a lookup table.
// Limit is 0 when the vendor reports only a share; Used is then a percentage.
type Window struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Plan     string `json:"plan,omitempty"`
	Kind     string `json:"kind"`
	// Label is the window's own name, when the vendor gave it one. A named allowance is not a
	// kind: Codex reports "GPT-5.3-Codex-Spark" beside its session and its week, and a slug in
	// `kind` would print that as a word the panel invented.
	Label string  `json:"label,omitempty"`
	Used  float64 `json:"used"`
	Limit float64 `json:"limit,omitempty"`
	Unit  Unit    `json:"unit"`
	// Span is how long the window lasts, in minutes, when the vendor states it. A label is
	// read from this rather than from the vendor's name for the window: Codex calls its weekly
	// allowance "primary", and a map from name to word printed a four day reset under
	// "Session" because of it.
	Span     int       `json:"span_minutes,omitempty"`
	ResetsAt time.Time `json:"resets_at,omitempty"`
	Provenance
}

// roundPercent keeps a derived share at the precision a panel can print.
//
// Vendors report fractions, and 1 - 0.9 is 9.999999999999998 in binary floating point. A
// window that reads "9.999999999999998% used" is not more accurate than "10% used"; it is
// the same number with the arithmetic showing.
func roundPercent(value float64) float64 {
	return math.Round(value*100) / 100
}

// spanForKind is the length, in minutes, of the periods vendors name in a fixed vocabulary.
// A reader that knows its own period states it here so the panel labels the window from its
// length rather than from a lookup of names, which is what printed a Codex month as "Session".
func spanForKind(kind string) int {
	switch kind {
	case "five_hour":
		return 5 * 60
	case "daily":
		return 24 * 60
	case "seven_day":
		return 7 * 24 * 60
	case "monthly":
		return 30 * 24 * 60
	}
	return 0
}

// Reader reads the windows of one account.
type Reader interface {
	Windows() ([]Window, error)
}
