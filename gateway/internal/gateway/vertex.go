package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// Vertex is a key that mints, so the proxy cannot treat its secret as a bearer.
//
// A Vertex connection stores the service account file itself. Every request needs a short-lived
// access token signed from that file, and minting one is an RSA signature plus a network round
// trip: too much per request, so the token is cached until shortly before it expires.

// vertexTokens caches one minted bearer per connection.
var vertexTokens = struct {
	mu     sync.Mutex
	tokens map[string]oauth.VertexToken
}{tokens: map[string]oauth.VertexToken{}}

// vertexScopeOf is how long before expiry a cached token stops being used. A minute is enough for
// a request in flight to finish and short enough that a clock skew cannot spend a dead token.
const vertexSkew = time.Minute

// vertexBearer returns a bearer for this connection, minting one when the cache has none.
func (s *Server) vertexBearer(ctx context.Context, id, raw string) (string, error) {
	now := time.Now()
	vertexTokens.mu.Lock()
	cached, ok := vertexTokens.tokens[id]
	vertexTokens.mu.Unlock()
	if ok && now.Add(vertexSkew).Before(cached.Expiry) {
		return cached.Access, nil
	}
	key, err := oauth.ParseVertexKey(raw)
	if err != nil {
		return "", err
	}
	token, err := oauth.MintVertexToken(ctx, key, now)
	if err != nil {
		return "", err
	}
	vertexTokens.mu.Lock()
	vertexTokens.tokens[id] = token
	vertexTokens.mu.Unlock()
	return token.Access, nil
}

// isVertexConnection says whether this connection's secret is a service account file rather than a
// bearer. The kind is enough: a row exists only when a person chose it.
func isVertexConnection(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "vertex")
}

// ErrVertexNoKey is the sentence a row shows before anything is pasted into it.
var ErrVertexNoKey = errors.New("vertex: this connection has no service account key")
