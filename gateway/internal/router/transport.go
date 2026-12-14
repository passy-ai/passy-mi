package router

import (
	"net/http"
	"strings"
)

// Inbound headers that must never leave this process. The caller's credential is a virtual key
// this daemon minted; forwarding it would ask a vendor to accept a key that is not theirs, and
// forwarding it beside a real credential would hand the caller's key to the vendor.
var strippedInbound = map[string]bool{
	"Authorization":       true,
	"Proxy-Authorization": true,
	"X-Api-Key":           true,
	"Cookie":              true,
	"Cookie2":             true,
	"Host":                true,
	"Content-Length":      true,
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

// Outbound copies a caller's headers into one safe to send upstream.
//
// It is a copy, not a filter on the caller's map: the request object is reused by the gate and
// the metrics, and removing a header from it would change what the rest of the daemon sees.
func Outbound(in http.Header) http.Header {
	out := make(http.Header, len(in))
	for name, values := range in {
		canonical := http.CanonicalHeaderKey(name)
		if strippedInbound[canonical] {
			continue
		}
		// Forwarding headers are per-hop; keeping them makes the next hop treat the request
		// as part of a connection it knows nothing about.
		if strings.HasPrefix(strings.ToLower(canonical), "x-passy-") {
			continue
		}
		out[canonical] = append([]string(nil), values...)
	}
	return out
}

// StripAuth is a RoundTripper for the pass-through routes: paths this daemon does not understand
// are relayed to the upstream unchanged, but never with the caller's credential attached.
//
// It sits in the transport layer rather than in a handler because that is the last point before
// the bytes leave the process — a handler that forgets to strip, or a redirect the client
// follows, cannot put the key back.
type StripAuth struct {
	Base http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t StripAuth) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	clone.Header = Outbound(req.Header)
	return base.RoundTrip(clone)
}
