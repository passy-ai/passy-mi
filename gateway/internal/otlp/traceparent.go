package otlp

import (
	"encoding/hex"
	"strings"
)

// ParseTraceparent reads a W3C traceparent header: `00-<32 hex trace>-<16 hex span>-<flags>`.
//
// It is what makes two tools share one trace. Without it an agent that records its own MCP tool
// calls and this gateway that records the completion they caused produce two traces about one
// piece of work, and no view can join them after the fact.
//
// A malformed header is not an error the caller should see: tracing is not worth failing a
// request over, so an unreadable one falls back to an id of our own.
func ParseTraceparent(header string) (traceID, spanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) < 4 {
		return "", "", false
	}
	if parts[0] != "00" && parts[0] != "01" {
		return "", "", false
	}
	trace, err := hex.DecodeString(parts[1])
	if err != nil || len(trace) != 16 {
		return "", "", false
	}
	span, err := hex.DecodeString(parts[2])
	if err != nil || len(span) != 8 {
		return "", "", false
	}
	// All zeroes is the spec's "invalid", and a collector rejects it as a real id.
	if strings.Trim(parts[1], "0") == "" || strings.Trim(parts[2], "0") == "" {
		return "", "", false
	}
	return strings.ToLower(parts[1]), strings.ToLower(parts[2]), true
}
