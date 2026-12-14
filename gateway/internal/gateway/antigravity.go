package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	sdk "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"

	"github.com/mnfst/llm-gateway/internal/limits"
	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Antigravity is the second subscription whose wire is not the caller's.
//
// A Google plan token may not call an OpenAI or Anthropic endpoint: everything goes through
// Cloud Code Assist, whose request is a Gemini call wrapped in an envelope
// (`{model, project, request, userAgent}`) and whose path is a method (`:generateContent`)
// rather than a resource. So the request is translated out through the same CLIProxyAPI
// translators the Codex connection uses, sent, and the answer translated back — the part we
// own is the envelope, the project lookup, the credential and the ledger row.
const (
	antigravityGeneratePath = "/v1internal:generateContent"
	antigravityStreamPath   = "/v1internal:streamGenerateContent"
	antigravityCodeAssist   = "/v1internal:loadCodeAssist"
	// antigravityUserAgent is what the envelope announces. The client family matters to the
	// backend; nothing else about this request tries to look like another client.
	antigravityUserAgent = "antigravity"
)

// forwardAntigravity translates the caller's body into a Cloud Code Assist call, sends it,
// and translates the answer back into whatever the caller speaks.
func (s *Server) forwardAntigravity(w http.ResponseWriter, r *http.Request, st *requestState, body []byte) {
	from, ok := clientFormat(r.URL.Path)
	if !ok {
		http.Error(w, `{"error":{"message":"an Antigravity connection answers /v1/chat/completions, /v1/messages and /v1/responses"}}`,
			http.StatusNotFound)
		st.finish(limits.Record{}, http.StatusNotFound)
		return
	}

	model := st.reqModel
	stream := streamRequested(body)
	converted := sdk.TranslateRequestByFormatName(from, sdk.FormatAntigravity, model, body, stream)
	if len(converted) == 0 {
		http.Error(w, `{"error":{"message":"could not translate the request for this plan"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}

	ctx := r.Context()
	envelope := antigravityEnvelope(converted, model, s.antigravityProject(ctx, st.provider, st.oauth))

	path := antigravityGeneratePath
	if stream {
		path = antigravityStreamPath + "?alt=sse"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, antigravityURL(st.provider.BaseURL, path), bytes.NewReader(envelope))
	if err != nil {
		http.Error(w, `{"error":{"message":"could not build the upstream request"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	antigravityHeaders(req, st.oauth)

	res, err := sharedTransport().RoundTrip(req)
	if err != nil {
		s.log.Printf("antigravity upstream error provider=%s: %v", st.provider.Name, err)
		http.Error(w, `{"error":{"message":"upstream request failed"}}`, http.StatusBadGateway)
		st.finish(limits.Record{}, http.StatusBadGateway)
		return
	}
	defer func() { _ = res.Body.Close() }()

	// A refusal is forwarded as it came: Google's own sentence ("the caller does not have
	// permission", "model not found") is what tells a person which plan or model to change.
	if res.StatusCode != http.StatusOK {
		payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		st.finish(limits.Record{}, res.StatusCode)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(payload)
		return
	}

	if !stream {
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxRequestBody))
		if err != nil {
			http.Error(w, `{"error":{"message":"could not read the upstream answer"}}`, http.StatusBadGateway)
			st.finish(limits.Record{}, http.StatusBadGateway)
			return
		}
		// The answer arrives inside the same envelope, and the translator unwraps it itself.
		translated := sdk.TranslateNonStreamByFormatName(ctx, sdk.FormatAntigravity, from, model, body, envelope, raw, new(any))
		if len(translated) == 0 {
			translated = antigravityUnwrap(raw)
		}
		st.observe(translated)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(translated)
		st.streamed = false
		st.finish(limits.Record{}, http.StatusOK)
		return
	}

	s.streamAntigravity(w, r, st, from, model, body, envelope, res)
}

// streamAntigravity relays Cloud Code Assist's event stream as the caller's own schema.
func (s *Server) streamAntigravity(w http.ResponseWriter, r *http.Request, st *requestState, from sdk.Format, model string, original, envelope []byte, res *http.Response) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	st.streamed = true

	ctx := r.Context()
	var param any
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	status := http.StatusOK
	defer func() { st.finish(limits.Record{}, status) }()

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		frame := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(frame) == 0 || bytes.Equal(frame, []byte("[DONE]")) {
			continue
		}
		frames := sdk.TranslateStreamByFormatName(ctx, sdk.FormatAntigravity, from, model, original, envelope, frame, &param)
		for _, translated := range frames {
			st.observe(translated)
			if !writeFrame(w, flusher, translated) {
				status = 0
				return
			}
		}
	}
	if err := scanner.Err(); err != nil {
		s.log.Printf("antigravity stream broke provider=%s: %v", st.provider.Name, err)
		status = http.StatusBadGateway
	}
}

// antigravityEnvelope wraps a translated Gemini call in the object the endpoint expects.
//
// The translators emit `{"project":"","request":{…},"model":""}`, which is the envelope with
// the two values they cannot know: the model the caller named, and the project this plan is
// attached to.
func antigravityEnvelope(translated []byte, model, project string) []byte {
	var doc map[string]any
	if err := json.Unmarshal(translated, &doc); err != nil {
		return translated
	}
	if model != "" {
		doc["model"] = model
	}
	if project != "" {
		doc["project"] = project
	}
	doc["userAgent"] = antigravityUserAgent
	wrapped, err := json.Marshal(doc)
	if err != nil {
		return translated
	}
	return wrapped
}

// antigravityUnwrap returns the Gemini call inside Cloud Code Assist's answer envelope.
//
// Both the single answer and every stream event are wrapped as `{"response":{…}}`. A frame
// without the wrapper is returned untouched, so a host that stops wrapping still works.
func antigravityUnwrap(payload []byte) []byte {
	var doc struct {
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil || len(doc.Response) == 0 {
		return payload
	}
	return doc.Response
}

func antigravityURL(base, path string) string {
	return strings.TrimRight(base, "/") + path
}

func antigravityHeaders(req *http.Request, credential *oauth.Credential) {
	req.Header.Set("authorization", "Bearer "+credential.Access)
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "text/event-stream, application/json")
	req.Header.Set("user-agent", antigravityUserAgent)
	if credential.Account != "" {
		req.Header.Set("x-activity-source", "antigravity")
	}
}

// antigravityProjects caches the project id per connection.
//
// Every request needs it in the envelope and it changes only if the person switches plans, so
// it is fetched once per connection rather than per call. A failed lookup is not cached: a
// network blip at the wrong moment should not pin an empty project for the life of the app.
var antigravityProjects = struct {
	sync.Mutex
	byKey map[string]string
}{byKey: make(map[string]string)}

// antigravityProject asks the plan which project this credential belongs to.
//
// An empty answer is not fatal — the envelope is still sent with whatever the CNCF call
// produced — because the alternative is refusing to try at all when the lookup service is
// having a bad minute.
func (s *Server) antigravityProject(ctx context.Context, provider settings.Provider, credential *oauth.Credential) string {
	if credential == nil {
		return ""
	}
	antigravityProjects.Lock()
	cached := antigravityProjects.byKey[provider.KeyID]
	antigravityProjects.Unlock()
	if cached != "" {
		return cached
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	body := bytes.NewReader([]byte(`{"metadata":{"pluginType":"GEMINI"}}`))
	req, err := http.NewRequestWithContext(lookupCtx, http.MethodPost,
		antigravityURL(provider.BaseURL, antigravityCodeAssist), body)
	if err != nil {
		return ""
	}
	antigravityHeaders(req, credential)

	res, err := sharedTransport().RoundTrip(req)
	if err != nil {
		s.log.Printf("antigravity project lookup failed provider=%s: %v", provider.Name, err)
		return ""
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		Project any `json:"cloudaicompanionProject"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&payload); err != nil {
		return ""
	}
	project := antigravityProjectID(payload.Project)
	if project != "" {
		antigravityProjects.Lock()
		antigravityProjects.byKey[provider.KeyID] = project
		antigravityProjects.Unlock()
	}
	return project
}

// antigravityProjectID reads a project id that arrives as a string on one plan and as an
// object on another.
func antigravityProjectID(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		if id, ok := typed["id"].(string); ok {
			return id
		}
	}
	return ""
}

// antigravityModelCache holds the last catalogue a plan named, per connection.
var antigravityModelCache = struct {
	sync.Mutex
	providerID string
	at         time.Time
	models     []modelEntry
}{}

// antigravityModels asks the plan which models it serves.
//
// A static list would be wrong within a week: this surface gains and retires models per plan,
// and a caller who types an id that is not on their plan gets a refusal from Google rather
// than a catalogue entry. Asking is one call per ten minutes.
func (s *Server) antigravityModels(provider settings.Provider, credential oauth.Credential) ([]modelEntry, error) {
	antigravityModelCache.Lock()
	cached, cachedAt, cachedFor := antigravityModelCache.models, antigravityModelCache.at, antigravityModelCache.providerID
	antigravityModelCache.Unlock()
	if cachedFor == provider.ID && time.Since(cachedAt) < codexModelsTTL {
		return cached, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	project := s.antigravityProject(ctx, provider, &credential)
	hints, status := sdkauth.FetchAntigravityAvailableModels(ctx, sdkauth.AntigravityModelProbeRequest{
		BaseURLs:    []string{provider.BaseURL},
		AccessToken: credential.Access,
		ProjectID:   project,
		UserAgent:   antigravityUserAgent,
	})
	if status != sdkauth.AntigravityProbeStatusSuccess || len(hints.ModelIDs) == 0 {
		return nil, errNoKey
	}

	ids := make([]string, 0, len(hints.ModelIDs))
	for id := range hints.ModelIDs {
		// The probe also hands back internal ids (`chat_20706`) that are not models: asking
		// for one answers "Model chat_20706 not found". They are not listed, so nothing can
		// pick one and fail on it.
		if isInternalModelID(id) {
			continue
		}
		// The plan also lists its retired Claude entries with a `-disabled` suffix. They are
		// not served: asking one answers a refusal, and listing them put two rows in the
		// catalogue that could only fail. The vendor's own mark is the filter.
		if strings.HasSuffix(id, "-disabled") {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	models := make([]modelEntry, 0, len(ids))
	for _, id := range ids {
		models = append(models, modelEntry{ID: id, Object: "model", OwnedBy: displayNameFor(provider.Kind)})
	}

	antigravityModelCache.Lock()
	antigravityModelCache.providerID, antigravityModelCache.at, antigravityModelCache.models = provider.ID, time.Now(), models
	antigravityModelCache.Unlock()
	return models, nil
}

// isInternalModelID reports the probe's bookkeeping entries: no vendor names a public model
// `chat_<number>`.
func isInternalModelID(id string) bool {
	rest, ok := strings.CutPrefix(id, "chat_")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
