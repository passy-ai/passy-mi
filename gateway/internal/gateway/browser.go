package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Browser sign-in is the flow for a provider whose only door is a consent page.
//
// Antigravity has no device endpoint and no CLI on this machine, so the gateway listens on
// the redirect port, the panel opens the consent URL, and the code comes back over loopback.
// The session shape is deliberately the same as the device one: the panel draws a pending
// sign-in, polls once per interval, and cancels if the person changes their mind. Only the
// middle of the sentence differs — a page instead of a code.
// browserFlow is all the gateway needs from a sign-in in progress, which is also what lets a
// test run the session logic without a browser or a consent screen.
type browserFlow interface {
	ConsentURL() string
	Poll() (oauth.Credential, bool, error)
	// SubmitCode finishes a flow with a code copied out of the page. Claude's consent ends
	// on a page that shows one; a loopback callback does not, which is why the panel only
	// offers the field for the providers that have one.
	SubmitCode(ctx context.Context, payload string) (oauth.Credential, error)
	// SignInState is the state a manual callback has to present. Read out so an outside
	// client can be handed the same value the loopback redirect carries.
	SignInState() string
	Cancel()
}

type browserSession struct {
	ID       string
	Provider string // catalogue slug: antigravity
	Kind     oauth.Kind
	Name     string
	Flow     browserFlow
	Created  time.Time
	// Deadline bounds how long the port stays held. A consent tab left open overnight must
	// not keep a listener on this machine for ever.
	Deadline time.Time
	Account  string
	Done     bool
	Failure  string
}

// startBrowserFlow is a variable for the same reason startDeviceFlow is: a test runs the
// whole flow without a browser, a consent screen, or a Google account.
var startBrowserFlow = func(kind oauth.Kind) (browserFlow, error) {
	flow, err := oauth.StartBrowser(kind)
	if err != nil {
		return nil, err
	}
	return flow, nil
}

var browserSessions = struct {
	sync.Mutex
	byID map[string]*browserSession
}{byID: map[string]*browserSession{}}

const browserSessionTTL = 10 * time.Minute

func putBrowserSession(session *browserSession) {
	browserSessions.Lock()
	defer browserSessions.Unlock()
	browserSessions.byID[session.ID] = session
	// One pending sign-in per provider: two flows would fight over the same callback port,
	// and the older one is the tab the person is actually looking at.
	for id, other := range browserSessions.byID {
		if id != session.ID && other.Provider == session.Provider && !other.Done {
			other.Flow.Cancel()
			delete(browserSessions.byID, id)
		}
	}
}

// liveBrowserSession is a sign-in for this provider that has not finished yet.
func liveBrowserSession(slug string) *browserSession {
	browserSessions.Lock()
	defer browserSessions.Unlock()
	for _, session := range browserSessions.byID {
		if session.Provider != slug || session.Done {
			continue
		}
		if time.Now().After(session.Deadline) {
			continue
		}
		return session
	}
	return nil
}

func getBrowserSession(id string) *browserSession {
	browserSessions.Lock()
	defer browserSessions.Unlock()
	session := browserSessions.byID[id]
	if session == nil {
		return nil
	}
	if !session.Done && time.Now().After(session.Deadline) {
		session.Flow.Cancel()
		session.Failure = "the sign-in timed out; start again"
		session.Done = true
	}
	return session
}

func dropBrowserSession(id string) {
	browserSessions.Lock()
	session := browserSessions.byID[id]
	delete(browserSessions.byID, id)
	browserSessions.Unlock()
	if session != nil {
		session.Flow.Cancel()
	}
}

// pruneBrowserSessions removes sessions that have been finished for a while, so a long-lived
// gateway does not accumulate one entry per sign-in the person ever attempted.
func pruneBrowserSessions() {
	browserSessions.Lock()
	defer browserSessions.Unlock()
	for id, session := range browserSessions.byID {
		if session.Done {
			if time.Since(session.Created) > browserSessionTTL {
				delete(browserSessions.byID, id)
			}
			continue
		}
		// A tab closed without finishing must not keep the callback port bound for the
		// life of the process: the deadline frees it, and the next attempt can start.
		if time.Now().After(session.Deadline) {
			session.Flow.Cancel()
			session.Failure = "the sign-in timed out; start again"
			session.Done = true
			delete(browserSessions.byID, id)
		}
	}
}

// browserKindFor is the catalogue slug → login kind mapping, in one place.
func browserKindFor(slug string) (oauth.Kind, bool) {
	switch slug {
	case "antigravity":
		return oauth.Antigravity, true
	case "anthropic", "claude":
		// The subscription plans a person actually owns: Claude Pro and Max. Signed in
		// here, not by driving a CLI, so no terminal window is involved.
		return oauth.ClaudeCode, true
	case "openai", "codex":
		return oauth.Codex, true
	case "devin":
		// A page that shows a code rather than redirecting, so it shares Claude's paste path.
		return oauth.Devin, true
	}
	return "", false
}

// startBrowser opens the consent page and hands back where to send the person.
func (s *Server) startBrowser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	slug := strings.ToLower(strings.TrimSpace(body.Provider))
	kind, ok := browserKindFor(slug)
	if !ok {
		writeDeviceError(w, http.StatusBadRequest, "this provider has no browser sign-in")
		return
	}
	// The session is keyed by the catalogue row, not by whatever name the caller used.
	// Two aliases for one plan ("claude" and "anthropic") used to make two sessions, and the
	// second could never bind the callback port the first was holding: the sign-in looked
	// broken while a working one was already waiting in a tab.
	if canonical := providerSlugFor(kind); canonical != "" {
		slug = canonical
	}

	session, err := s.beginBrowserSession(kind, slug, body.Name)
	if err != nil {
		writeDeviceError(w, http.StatusConflict, err.Error())
		return
	}

	writeJSON(w, map[string]any{"data": map[string]any{
		"session":       session.ID,
		"provider":      slug,
		"authorize_url": session.Flow.ConsentURL(),
		"interval":      2,
		"expires_in":    int(browserSessionTTL.Seconds()),
		"paste":         oauth.BrowserNeedsCode(kind),
	}})
}

// beginBrowserSession binds the callback port and registers the flow. One place, because
// both the sign-in route and the browser route have to produce the same session.
func (s *Server) beginBrowserSession(kind oauth.Kind, slug, name string) (*browserSession, error) {
	pruneBrowserSessions()
	// Pressing the button twice must not kill the tab the person is looking at. A second
	// start used to open a new flow and cancel the first, which closed the callback port
	// the first tab was going to land on: the consent page finished and the redirect said
	// "can't connect to localhost:1455", with nothing in the panel to explain it. One
	// pending sign-in per provider, handed back unchanged, is also what the poll loop and
	// the cancel button already assume.
	if existing := liveBrowserSession(slug); existing != nil {
		return existing, nil
	}
	flow, err := startBrowserFlow(kind)
	if err != nil {
		return nil, err
	}
	session := &browserSession{
		ID:       settings.NewID(),
		Provider: slug,
		Kind:     kind,
		Name:     name,
		Flow:     flow,
		Created:  time.Now(),
		Deadline: time.Now().Add(browserSessionTTL),
	}
	putBrowserSession(session)
	return session, nil
}

// pollBrowser stores the connection the first time the callback has produced one.
func (s *Server) pollBrowser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	session := getBrowserSession(body.Session)
	if session == nil {
		writeDeviceError(w, http.StatusNotFound, "that sign-in is not running any more")
		return
	}
	if session.Done {
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  doneOrFailed(session.Failure),
			"account": session.Account,
			"message": session.Failure,
		}})
		return
	}

	credential, done, err := session.Flow.Poll()
	if !done {
		writeJSON(w, map[string]any{"data": map[string]any{"status": "pending"}})
		return
	}
	if err != nil {
		session.Failure = err.Error()
		session.Done = true
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  "error",
			"message": session.Failure,
		}})
		return
	}

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	provider, err := s.storeLogin(ctx, session.Kind, session.Name, credential)
	if err != nil {
		session.Failure = err.Error()
		session.Done = true
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  "error",
			"message": session.Failure,
		}})
		return
	}
	if err := oauth.WritePoolFile(session.Kind, credential); err != nil {
		// A pool that cannot be written is worth a line in the gateway log and nothing
		// more: this connection works from our own store, which is where it is read from.
		s.log.Printf("pool credential for %s: %v", session.Kind, err)
	}

	session.Done = true
	session.Account = provider.Account
	writeJSON(w, map[string]any{"data": map[string]any{
		"status":  "done",
		"account": provider.Account,
		"id":      provider.ID,
		"name":    provider.Name,
	}})
}

// submitBrowserCode finishes a sign-in with the code the person copied out of the page.
//
// This is not a convenience: Claude's consent ends on a page that shows a code, and a browser
// that cannot reach loopback (a locked-down network, a second machine) can only finish here.
func (s *Server) submitBrowserCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
		Code    string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	session := getBrowserSession(strings.TrimSpace(body.Session))
	if session == nil {
		writeDeviceError(w, http.StatusNotFound, "that sign-in is not running any more")
		return
	}
	if session.Done {
		writeJSON(w, map[string]any{"data": map[string]any{
			"status":  doneOrFailed(session.Failure),
			"account": session.Account,
			"message": session.Failure,
		}})
		return
	}

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	credential, err := session.Flow.SubmitCode(ctx, body.Code)
	if err != nil {
		// The session stays open on a bad paste: the tab is still valid, and typing the code
		// again is the fix. Only the deadline ends it.
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}

	provider, err := s.storeLogin(ctx, session.Kind, session.Name, credential)
	if err != nil {
		session.Failure = err.Error()
		session.Done = true
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := oauth.WritePoolFile(session.Kind, credential); err != nil {
		s.log.Printf("pool credential for %s: %v", session.Kind, err)
	}

	session.Done = true
	session.Account = provider.Account
	writeJSON(w, map[string]any{"data": map[string]any{
		"status":  "done",
		"account": provider.Account,
		"id":      provider.ID,
		"name":    provider.Name,
	}})
}

// cancelBrowser frees the callback port: a sign-in nobody is going to finish must not keep a
// listener behind, and a port still held is a second attempt that cannot start.
func (s *Server) cancelBrowser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	dropBrowserSession(strings.TrimSpace(body.Session))
	writeJSON(w, map[string]any{"data": map[string]any{"status": "cancelled"}})
}

// doneOrFailed collapses the two terminal states into the word the poll answers with: a
// session that finished with an error is an error, not a sign-in.
func doneOrFailed(failure string) string {
	if failure != "" {
		return "error"
	}
	return "done"
}
