package gateway

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// The CLIProxyAPI management surface, in the subset another app actually drives.
//
// Passy Bar has its own `/v1` routes, which are typed and nicer. This exists so a tool
// written against CLIProxyAPI can point at this gateway instead: Quotio and VibeProxy ask
// for an auth URL, watch `auth-files`, and post a pasted code back. Same handlers
// underneath, different names on the door.
//
// Only the operator may drive it: these routes start a sign-in and delete credentials, and
// a card is an agent's credential, not this machine's.
func (s *Server) managementRoute(w http.ResponseWriter, r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	if path != "/v0/management" && !strings.HasPrefix(path, "/v0/management/") {
		return false
	}
	if !s.isOperator(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="passy-bar-gateway"`)
		http.Error(w, `{"error":{"message":"this route needs the gateway key"}}`, http.StatusUnauthorized)
		return true
	}

	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "-auth-url"):
		provider := strings.TrimSuffix(strings.TrimPrefix(path, "/v0/management/"), "-auth-url")
		s.managementAuthURL(w, r, provider)
	case path == "/v0/management/auth-files" && r.Method == http.MethodGet:
		s.managementAuthFiles(w, r)
	case path == "/v0/management/auth-files" && r.Method == http.MethodDelete:
		s.managementDeleteAuthFile(w, r)
	case path == "/v0/management/oauth-callback" && r.Method == http.MethodPost:
		s.managementCallback(w, r)
	default:
		http.NotFound(w, r)
	}
	return true
}

// isOperator accepts the gateway's own key and nothing else. A card is how an agent proves
// it may spend; it is not how anyone adds an account to this machine.
func (s *Server) isOperator(r *http.Request) bool {
	cfg := s.cfg.Store.Snapshot()
	if cfg.GatewayKey == "" {
		return false
	}
	presented := gatewayKeyHeader(r)
	if presented == "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			presented = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		}
	}
	if presented == "" {
		presented = strings.TrimSpace(r.Header.Get("X-Api-Key"))
	}
	return presented == cfg.GatewayKey
}

// refuseOperator answers a caller that did not present the gateway key. One sentence, no echo
// of what they sent, the same shape the proxy's refusals use.
func (s *Server) refuseOperator(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="passy-bar-gateway"`)
	http.Error(w, `{"error":{"message":"this route needs the gateway key"}}`, http.StatusUnauthorized)
}

// managementAuthURL starts the same browser sign-in the panel starts, and answers in the
// shape these clients parse: `{status, url, state}`.
func (s *Server) managementAuthURL(w http.ResponseWriter, r *http.Request, provider string) {
	kind, ok := browserKindFor(provider)
	if !ok {
		writeDeviceError(w, http.StatusNotFound, "no browser sign-in for "+provider)
		return
	}
	// The state lives in CLIProxyAPI's answer because their client posts it back with the
	// code. Ours validates it there, so it is the same value, not a second one.
	session, err := s.beginBrowserSession(kind, providerSlugFor(kind), "")
	if err != nil {
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"status": "ok",
		"url":    session.Flow.ConsentURL(),
		"state":  session.Flow.SignInState(),
	})
}

// managementAuthFiles lists the shared pool: one row per file, with the fields these clients
// read. It is the same directory CLIProxyAPI writes, so this is a listing, not a second
// store.
func (s *Server) managementAuthFiles(w http.ResponseWriter, r *http.Request) {
	dir := oauth.PoolDir()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		writeDeviceError(w, http.StatusBadGateway, "could not read the credential pool")
		return
	}
	files := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		files = append(files, map[string]any{
			"name":         entry.Name(),
			"path":         full,
			"type":         text(doc["type"]),
			"email":        text(doc["email"]),
			"expired":      text(doc["expired"]),
			"last_refresh": text(doc["last_refresh"]),
			"accounts":     1,
			"size":         len(raw),
		})
	}
	writeJSON(w, map[string]any{"files": files})
}

// text reads a JSON string field out of a pool file without a second struct.
func text(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// managementDeleteAuthFile removes one file from the pool. Deleting something that is not
// there is not an error: the caller wanted it gone and it is.
func (s *Server) managementDeleteAuthFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" || strings.ContainsAny(name, "/\\") || !strings.HasSuffix(name, ".json") {
		writeDeviceError(w, http.StatusBadRequest, "name must be one file in the pool")
		return
	}
	path := filepath.Join(oauth.PoolDir(), name)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		writeDeviceError(w, http.StatusBadGateway, "could not remove that file")
		return
	}
	writeJSON(w, map[string]any{"status": "ok"})
}

// managementCallback finishes a sign-in with a code another app copied out of the page.
//
// The session is found by provider, like the panel finds it: there is one sign-in in flight
// per provider, and the state that came back with the request is checked against it.
func (s *Server) managementCallback(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Code     string `json:"code"`
		State    string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "could not read the request")
		return
	}
	kind, ok := browserKindFor(strings.TrimSpace(body.Provider))
	if !ok {
		writeDeviceError(w, http.StatusNotFound, "no browser sign-in for "+body.Provider)
		return
	}
	session := liveBrowserSession(providerSlugFor(kind))
	if session == nil {
		writeDeviceError(w, http.StatusNotFound, "no sign-in is in flight for that provider")
		return
	}
	payload := strings.TrimSpace(body.Code)
	if state := strings.TrimSpace(body.State); state != "" && !strings.Contains(payload, "#") {
		payload += "#" + state
	}
	credential, err := session.Flow.SubmitCode(r.Context(), payload)
	if err != nil {
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}
	provider, err := s.storeLogin(r.Context(), session.Kind, session.Name, credential)
	if err != nil {
		writeDeviceError(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = oauth.WritePoolFile(session.Kind, credential)
	session.Done = true
	session.Account = provider.Account
	writeJSON(w, map[string]any{"status": "ok", "account": provider.Account, "id": provider.ID})
}
