package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// nameTestServer is a gateway with the given connections in its document and nothing else.
func nameTestServer(t *testing.T, providers []settings.Provider) *Server {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.LoadAt(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(doc *settings.Settings) error {
		doc.Providers = providers
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &Server{cfg: Config{Store: store}}
}

// A name is how a person tells two connections apart and how an agent addresses one, so the
// second connection may not take a name the first already has.
func TestANameIsNotGivenTwice(t *testing.T) {
	srv := nameTestServer(t, []settings.Provider{
		{ID: "a", Name: "My Gateway", Kind: "custom"},
	})
	if !srv.nameTaken("My Gateway", "") {
		t.Error("an exact name was not seen as taken")
	}
	// Case and surrounding space are not what tells two rows apart: the panel would draw them
	// identically and an agent's route would be ambiguous.
	if !srv.nameTaken("  my gateway  ", "") {
		t.Error("a name differing only in case and space was not seen as taken")
	}
	if srv.nameTaken("Other Gateway", "") {
		t.Error("a different name was reported as taken")
	}
	// A rename that leaves its own name alone must not collide with itself.
	if srv.nameTaken("My Gateway", "a") {
		t.Error("a connection's own name was reported as somebody else's")
	}
	if srv.nameTaken("", "") {
		t.Error("an empty name was reported as taken")
	}
}

// The refusal is a JSON document, not plain text: the panel reads a message out of `error`,
// and a name containing a quote must not be able to break the body it arrives in.
func TestTheNameRefusalIsJSONWhateverTheNameIs(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeError(recorder, http.StatusConflict, `a connection named "a "quoted" name" already exists`)

	if got := recorder.Code; got != http.StatusConflict {
		t.Fatalf("status = %d, want 409", got)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type = %q, want application/json", got)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not JSON: %v (body %q)", err, recorder.Body.String())
	}
	if !strings.Contains(body.Error.Message, "already exists") {
		t.Errorf("message = %q, want the refusal's sentence", body.Error.Message)
	}
}
