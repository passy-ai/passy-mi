package gateway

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

// vertexKeyFor builds a service account file pointed at a local token endpoint.
func vertexKeyFor(t *testing.T, tokenURL string) string {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	document := map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "runner@test-project.iam.gserviceaccount.com",
		"token_uri":    tokenURL,
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Criterion: a Vertex connection stores a service account file, so a request must carry a minted
// bearer rather than the file. The token is cached because signing one per request is an RSA
// signature plus a round trip.
func TestVertexConnectionSendsAMintedBearerOnce(t *testing.T) {
	mints := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mints++
		_, _ = w.Write([]byte(`{"access_token":"ya29.minted","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)

	key := vertexKeyFor(t, srv.URL)
	server := &Server{}
	first, err := server.vertexBearer(context.Background(), "vertex-1", key)
	if err != nil {
		t.Fatal(err)
	}
	if first != "ya29.minted" {
		t.Fatalf("bearer = %q", first)
	}
	second, err := server.vertexBearer(context.Background(), "vertex-1", key)
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("second bearer = %q, want the cached one", second)
	}
	if mints != 1 {
		t.Fatalf("mints = %d, want 1: the token is cached until it expires", mints)
	}
}

// A pasted key that is not a service account has to fail with a sentence rather than send the file
// upstream as if it were a bearer.
func TestVertexBearerRefusesSomethingThatIsNotAKey(t *testing.T) {
	server := &Server{}
	if _, err := server.vertexBearer(context.Background(), "vertex-2", "sk-not-a-service-account"); err == nil {
		t.Fatal("expected a refusal")
	}
	_ = time.Now
}
