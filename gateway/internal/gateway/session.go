package gateway

import (
	"net/http"
	"strings"
)

// sessionHeaderNames are the headers an agent already sends to say which of its sessions this
// request belongs to. None is required, and every one is optional: the first that carries a
// value is the session.
//
// They are read rather than invented because a session id is the agent's own handle: a value
// this gateway made up would group requests the agent did not group.
var sessionHeaderNames = []string{"x-session-id", "x-session-affinity", "x-request-id"}

// sessionFor reads the agent's own session id off the request.
//
// A header is arbitrary bytes, so it is trimmed and capped: the ledger stores it, and a caller
// that sent a kilobyte of session must not make every row a kilobyte wide.
func sessionFor(r *http.Request) string {
	for _, name := range sessionHeaderNames {
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			if len(value) > 128 {
				value = value[:128]
			}
			return value
		}
	}
	return ""
}
