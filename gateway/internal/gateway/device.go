package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Device sign-in is the flow for the providers nobody installs a CLI for.
//
// The panel asks for a code, shows it, and polls this process until the person finishes in
// a browser. The session lives here rather than in the panel because only the gateway can
// store the credential, and because a second panel window must see the same pending
// sign-in instead of starting a second one.
//
// A session is not durable on purpose: abandoning a sign-in should leave nothing behind. A
// completed one is stored as an ordinary connection, so nothing about routing knows or
// cares that it arrived this way.
type deviceSession struct {
	ID       string
	Provider string // catalogue slug: copilot, xai, moonshot, meta
	Kind     oauth.Kind
	Name     string
	Start    oauth.DeviceStart
	Deadline time.Time
	Created  time.Time
	Account  string
	Done     bool
	Failure  string
	/// The earliest moment GitHub will accept another poll. Its device flow answers
	/// `slow_down` when asked faster than the `interval` it handed out, and a panel that polls
	/// every three seconds earns `slow_down` for ever: the approval lands, and every poll after
	/// it is refused for pacing rather than answered with the token.
	NextPoll time.Time
}

// The two oauth calls are variables for the same reason readCLICredential is: a test has to
// be able to run the whole flow without a browser or a provider account.
var (
	startDeviceFlow = oauth.StartDevice
	pollDeviceFlow  = oauth.PollDevice
)

// deviceSessions is process state, guarded the way the rest of the gateway's in-flight
// state is: a short critical section, never held across a network call.
var deviceSessions = struct {
	sync.Mutex
	byID map[string]*deviceSession
}{byID: map[string]*deviceSession{}}

func putDeviceSession(session *deviceSession) {
	deviceSessions.Lock()
	defer deviceSessions.Unlock()
	deviceSessions.byID[session.ID] = session
	// One sign-in per provider at a time: two pending codes for the same provider is a
	// panel bug, and the older one would be the one the person is actually typing into.
	for id, other := range deviceSessions.byID {
		if id != session.ID && other.Provider == session.Provider && !other.Done {
			delete(deviceSessions.byID, id)
		}
	}
	pruneDeviceSessions()
}

func getDeviceSession(id string) *deviceSession {
	deviceSessions.Lock()
	defer deviceSessions.Unlock()
	return deviceSessions.byID[id]
}

func dropDeviceSession(id string) {
	deviceSessions.Lock()
	defer deviceSessions.Unlock()
	delete(deviceSessions.byID, id)
}

// pruneDeviceSessions forgets the ones nobody is waiting for any more. A code that expired
// ten minutes ago is not a session, it is a leak.
func pruneDeviceSessions() {
	now := time.Now()
	for id, session := range deviceSessions.byID {
		if now.After(session.Deadline.Add(10 * time.Minute)) {
			delete(deviceSessions.byID, id)
		}
	}
}

// startDevice begins one device sign-in for a catalogue slug.
func (s *Server) startDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	slug := strings.ToLower(strings.TrimSpace(body.Provider))
	kind, ok := deviceKindFor(slug)
	if !ok {
		writeDeviceError(w, http.StatusBadRequest, "this provider has no device sign-in")
		return
	}

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	start, err := startDeviceFlow(ctx, kind)
	if err != nil {
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}

	session := &deviceSession{
		ID:       settings.NewID(),
		Provider: slug,
		Kind:     kind,
		Name:     body.Name,
		Start:    start,
		Created:  time.Now(),
		Deadline: time.Now().Add(start.Expires),
	}
	putDeviceSession(session)

	writeJSON(w, map[string]any{"data": map[string]any{
		"session":      session.ID,
		"provider":     slug,
		"user_code":    start.UserCode,
		"verify_url":   start.VerifyURL,
		"complete_url": start.CompleteURL,
		"interval":     int(start.Interval.Seconds()),
		"expires_in":   int(start.Expires.Seconds()),
	}})
}

// pollDevice asks once whether the code has been entered, and stores the connection the
// first time it has. Polling after that is a no-op that still answers "done", so a dropped
// response cannot lose a sign-in that already succeeded.
func (s *Server) pollDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	session := getDeviceSession(body.Session)
	if session == nil {
		writeDeviceError(w, http.StatusNotFound, "that sign-in is not running any more")
		return
	}
	if session.Done {
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  "done",
			"account": session.Account,
		}})
		return
	}
	if session.Failure != "" {
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  "error",
			"message": session.Failure,
		}})
		return
	}
	if time.Now().After(session.Deadline) {
		session.Failure = "the code expired; start again"
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  "error",
			"message": session.Failure,
		}})
		return
	}

	// Wait out the interval before asking GitHub anything. The panel may poll as often as it
	// likes; the vendor's pacing is this handler's to respect, and a poll that arrives early is
	// not free -- it is the very thing that produces `slow_down`.
	if wait := time.Until(session.NextPoll); wait > 0 {
		if wait > 25*time.Second {
			wait = 25 * time.Second
		}
		time.Sleep(wait)
	}
	interval := session.Start.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	credential, err := pollDeviceFlow(ctx, session.Start)
	// The device flow is the one sign-in the person cannot see from here: GitHub says "all
	// set" and everything after that happens on this machine. One line per poll is what turns
	// "it did not work" into a named step.
	if err != nil {
		s.log.Printf("device %s: poll answered %v", session.Kind, err)
	}
	switch {
	case err == nil:
	case errors.Is(err, oauth.ErrDeviceSlowDown):
		// The RFC's answer to `slow_down` is to add five seconds and keep going, which is what
		// turns an endless loop into a flow that finishes.
		interval += 5 * time.Second
		session.Start.Interval = interval
		session.NextPoll = time.Now().Add(interval)
		writeJSON(w, map[string]any{"data": map[string]any{"status": "pending"}})
		return
	case errors.Is(err, oauth.ErrDevicePending):
		session.NextPoll = time.Now().Add(interval)
		writeJSON(w, map[string]any{"data": map[string]any{"status": "pending"}})
		return
	case errors.Is(err, oauth.ErrDeviceDenied):
		session.Failure = "the sign-in was denied"
		writeJSON(w, map[string]any{"data": map[string]any{"status": "error", "message": session.Failure}})
		return
	case errors.Is(err, oauth.ErrDeviceUsed):
		session.Failure = "that code was already used; start again"
		writeJSON(w, map[string]any{"data": map[string]any{"status": "error", "message": session.Failure}})
		return
	case errors.Is(err, oauth.ErrDeviceExpired):
		session.Failure = "the code expired; start again"
		writeJSON(w, map[string]any{"data": map[string]any{"status": "error", "message": session.Failure}})
		return
	default:
		// A transport failure is not a verdict: the person may still be typing, and the panel
		// keeps polling. Anything the provider actually said is a verdict, though, and this
		// branch used to swallow all of it as "pending" -- which is how a spent code kept the
		// row saying "Waiting for GitHub Copilot…" for ever after GitHub said you were set.
		if isTransportError(err) {
			writeJSON(w, map[string]any{"data": map[string]any{"status": "pending"}})
			return
		}
		session.Failure = err.Error()
		writeJSON(w, map[string]any{"data": map[string]any{"status": "error", "message": session.Failure}})
		return
	}

	// The store is not the panel's request. A client that gives up after its own timeout has
	// still had its code exchanged at GitHub, and a code is single use: aborting the save with
	// that request would consume the sign-in and leave nothing behind it.
	provider, err := s.storeLogin(context.Background(), session.Kind, session.Name, credential)
	if err != nil {
		s.log.Printf("device %s: storing the credential failed: %v", session.Kind, err)
		session.Failure = err.Error()
		writeJSON(w, map[string]any{"data": map[string]any{"status": "error", "message": session.Failure}})
		return
	}

	if err := oauth.WritePoolFile(session.Kind, credential); err != nil {
		// The pool is for other tools; a failure to write it must not fail a sign-in that
		// already works from our own store.
		s.log.Printf("pool credential for %s: %v", session.Kind, err)
	}

	s.log.Printf("device %s: signed in as %s, stored as %s", session.Kind, provider.Account, provider.ID)
	session.Done = true
	session.Account = provider.Account
	writeJSON(w, map[string]any{"data": map[string]any{
		"status":  "done",
		"account": provider.Account,
		"id":      provider.ID,
		"name":    provider.Name,
		"auth":    "oauth",
	}})
}

// cancelDevice forgets a pending session. The provider-side code is left to expire, which
// is the only revocation a device flow offers.
func (s *Server) cancelDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	dropDeviceSession(body.Session)
	writeJSON(w, map[string]any{"data": map[string]any{"status": "cancelled"}})
}

// deviceKindFor maps a catalogue slug to the device login behind it.
func deviceKindFor(slug string) (oauth.Kind, bool) {
	switch slug {
	case "copilot":
		return oauth.Copilot, true
	case "xai":
		return oauth.Grok, true
	case "moonshot":
		return oauth.Kimi, true
	case "meta":
		return oauth.Meta, true
	}
	return "", false
}

// isTransportError separates "this Mac could not ask" from "the provider answered". Only the
// first is worth waiting on: the second is a verdict about the code.
func isTransportError(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func writeDeviceError(w http.ResponseWriter, status int, message string) {
	writeJSONStatus(w, status, map[string]any{"error": map[string]any{"message": message}})
}

// contextWithTimeout keeps a slow provider from holding a panel request open forever.
func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
