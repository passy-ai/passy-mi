package gateway

import (
	"crypto/sha256"
	"encoding/hex"
)

// openCodeSession is the stable session id the OpenCode Go plan wants on every request. It is
// derived from the connection rather than random so one connection keeps one session across
// restarts: the plan routes on it, and a fresh id per request would defeat that.
func openCodeSession(providerID string) string {
	sum := sha256.Sum256([]byte("passy-mi-opencode-go:" + providerID))
	return hex.EncodeToString(sum[:16])
}
