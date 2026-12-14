package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
)

// Gate is the panic switch and the authentication middleware around it.
//
// The switch is an atomic bool read on the request path, not a database flag or a config file:
// the promise it makes is "the next request is refused", and that promise has to hold even if
// the disk is full, the control socket is wedged or the settings document is being written.
type Gate struct {
	paused atomic.Bool
	log    *log.Logger
}

// NewGate returns a gate that starts open — a daemon that refuses traffic until someone finds
// a menu is a daemon that looks broken.
func NewGate(logger *log.Logger) *Gate {
	if logger == nil {
		logger = log.Default()
	}
	return &Gate{log: logger}
}

// Pause stops all data-plane traffic.
func (g *Gate) Pause() {
	if g.paused.CompareAndSwap(false, true) {
		g.log.Printf("auth: panic switch ON — every proxy request now answers 503")
	}
}

// Resume lets traffic through again.
func (g *Gate) Resume() {
	if g.paused.CompareAndSwap(true, false) {
		g.log.Printf("auth: panic switch off — proxy traffic resumes")
	}
}

// Paused reports the switch.
func (g *Gate) Paused() bool { return g.paused.Load() }

// keyContext carries the verified key to the proxy handler.
type keyContext struct{}

// KeyFrom returns the verified key a previous Gate.Wrap stashed on the request.
func KeyFrom(ctx context.Context) (Key, bool) {
	key, ok := ctx.Value(keyContext{}).(Key)
	return key, ok
}

// Wrap is the only way into the data plane. In order: pause, then key.
//
// The pause comes first because its purpose is to stop everything, including a request whose
// key is fine — a person hits panic because something is spending money, and "your key is
// valid" is not the answer they are looking for.
func (g *Gate) Wrap(store *Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.Paused() {
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusServiceUnavailable, "gateway is paused", "paused")
			return
		}
		raw := bearerToken(r)
		if raw == "" {
			writeError(w, http.StatusUnauthorized, "a virtual key is required", "missing_key")
			return
		}
		key, err := store.Verify(raw)
		if err != nil {
			// Malformed and unknown answer the same way: telling a caller which half of a key
			// was wrong is free help nobody asked for.
			writeError(w, http.StatusUnauthorized, "invalid virtual key", "invalid_key")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyContext{}, key)))
	})
}

// bearerToken reads the key from either header shape, because clients disagree: OpenAI SDKs
// send `Authorization: Bearer`, Anthropic ones send `x-api-key`.
func bearerToken(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
			return strings.TrimSpace(auth[7:])
		}
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

// StatusFor maps a refusal to the status a client expects. Budget exhaustion is 402: the caller
// is authenticated and allowed, they have simply run out — which is not 401 and not 429.
func StatusFor(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, ErrPaused):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrModelNotAllowed):
		return http.StatusForbidden
	case errors.Is(err, ErrBudgetExhausted):
		return http.StatusPaymentRequired
	case errors.Is(err, ErrMalformed), errors.Is(err, ErrNotFound):
		return http.StatusUnauthorized
	default:
		return http.StatusInternalServerError
	}
}

func writeError(w http.ResponseWriter, status int, message, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": message, "type": "invalid_request_error", "code": code},
	})
}
