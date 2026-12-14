package oauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// vertexKeyJSON builds a service account file the way Google's console hands one over, with a key
// generated here so the test needs nothing from a real account.
func vertexKeyJSON(t *testing.T, tokenURI string) string {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	document := map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"private_key":  string(encoded),
		"client_email": "runner@test-project.iam.gserviceaccount.com",
		"token_uri":    tokenURI,
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Criterion: a service account is a key that mints a bearer, not a subscription with a seat, so the
// app must be able to turn the pasted file into a working token without inventing a consent page.
func TestVertexMintsABearerFromTheKey(t *testing.T) {
	var gotAssertion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if grant := r.Form.Get("grant_type"); grant != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("grant_type = %q", grant)
		}
		gotAssertion = r.Form.Get("assertion")
		_, _ = w.Write([]byte(`{"access_token":"ya29.test","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)

	key, err := ParseVertexKey(vertexKeyJSON(t, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if key.ProjectID != "test-project" {
		t.Fatalf("project = %q", key.ProjectID)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	token, err := MintVertexToken(context.Background(), key, now)
	if err != nil {
		t.Fatal(err)
	}
	if token.Access != "ya29.test" {
		t.Fatalf("access = %q", token.Access)
	}
	if !token.Expiry.Equal(now.Add(time.Hour)) {
		t.Fatalf("expiry = %v", token.Expiry)
	}
	// The assertion has to be three base64url parts, because that is the only shape Google reads.
	parts := 0
	for _, part := range splitDots(gotAssertion) {
		if part != "" {
			parts++
		}
	}
	if parts != 3 {
		t.Fatalf("assertion has %d parts, want 3", parts)
	}
}

// A file that is not a service account must be refused with a sentence, not with an empty token.
func TestVertexRefusesAFileWithoutAKey(t *testing.T) {
	if _, err := ParseVertexKey(`{"type":"service_account","project_id":"p"}`); err == nil {
		t.Fatal("expected a refusal for a key with no private_key")
	}
	if _, err := ParseVertexKey("not json"); err == nil {
		t.Fatal("expected a refusal for a file that is not JSON")
	}
}

func splitDots(value string) []string {
	var parts []string
	current := ""
	for _, r := range value {
		if r == '.' {
			parts = append(parts, current)
			current = ""
			continue
		}
		current += string(r)
	}
	return append(parts, current)
}
