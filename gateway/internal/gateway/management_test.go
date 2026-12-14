package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: a client written against CLIProxyAPI's management API can list the pool and
// remove one file, with the operator key and with nothing else.
func TestManagementAuthFilesListAndDelete(t *testing.T) {
	pool := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", pool)
	file := filepath.Join(pool, "claude-me@example.dog.json")
	payload := `{"type":"claude","email":"me@example.dog","access_token":"sk-ant-pooled","expired":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(file, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	key := srv.cfg.Store.Snapshot().GatewayKey

	list := func(authorization string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/v0/management/auth-files", nil)
		if authorization != "" {
			request.Header.Set("Authorization", "Bearer "+authorization)
		}
		recorder := httptest.NewRecorder()
		srv.managementRoute(recorder, request)
		return recorder
	}

	if code := list("").Code; code != http.StatusUnauthorized {
		t.Errorf("without a key = %d, want 401", code)
	}

	recorder := list(key)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", recorder.Code, recorder.Body)
	}
	var body struct {
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(body.Files) != 1 || body.Files[0]["name"] != "claude-me@example.dog.json" {
		t.Fatalf("files = %v", body.Files)
	}
	if body.Files[0]["email"] != "me@example.dog" || body.Files[0]["type"] != "claude" {
		t.Errorf("row = %v", body.Files[0])
	}

	remove := httptest.NewRequest(http.MethodDelete,
		"/v0/management/auth-files?name=claude-me@example.dog.json", nil)
	remove.Header.Set("Authorization", "Bearer "+key)
	deleteRecorder := httptest.NewRecorder()
	srv.managementRoute(deleteRecorder, remove)
	if deleteRecorder.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", deleteRecorder.Code, deleteRecorder.Body)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("the file is still there")
	}

	// A name that is not one file in the pool is refused rather than joined onto a path.
	bad := httptest.NewRequest(http.MethodDelete, "/v0/management/auth-files?name=../../etc/passwd", nil)
	bad.Header.Set("Authorization", "Bearer "+key)
	badRecorder := httptest.NewRecorder()
	srv.managementRoute(badRecorder, bad)
	if badRecorder.Code != http.StatusBadRequest {
		t.Errorf("traversal = %d, want 400", badRecorder.Code)
	}
}

// Criterion: the management auth-url answers in the shape those clients parse, and a card
// is not enough to drive it.
func TestManagementAuthURLNeedsTheOperatorKey(t *testing.T) {
	savedStart := startBrowserFlow
	t.Cleanup(func() { startBrowserFlow = savedStart; pruneBrowserSessions() })
	startBrowserFlow = func(kind oauth.Kind) (browserFlow, error) {
		return &fakeBrowser{url: "https://claude.ai/oauth/authorize?state=abc"}, nil
	}

	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	key := srv.cfg.Store.Snapshot().GatewayKey

	request := httptest.NewRequest(http.MethodGet, "/v0/management/anthropic-auth-url", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	recorder := httptest.NewRecorder()
	srv.managementRoute(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body["status"] != "ok" || !strings.Contains(body["url"].(string), "claude.ai") {
		t.Errorf("body = %v", body)
	}
	if body["state"] == "" {
		t.Error("no state to post back")
	}

	// A card is an agent's credential, not this machine's. Made here first, so the check
	// is against a token that exists rather than against an empty string.
	_ = srv.cfg.Store.Update(func(doc *settings.Settings) error {
		doc.Cards = append(doc.Cards, settings.Card{ID: "card-1", Name: "agent", Token: "me_live_card"})
		return nil
	})
	if code := postCard(srv, "/v0/management/anthropic-auth-url"); code != http.StatusUnauthorized {
		t.Errorf("card = %d, want 401", code)
	}
}

// postCard drives a management route with a real card token in hand.
func postCard(srv *Server, path string) int {
	var card string
	for _, candidate := range srv.cfg.Store.Snapshot().Cards {
		card = candidate.Token
	}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer "+card)
	recorder := httptest.NewRecorder()
	srv.managementRoute(recorder, request)
	return recorder.Code
}
