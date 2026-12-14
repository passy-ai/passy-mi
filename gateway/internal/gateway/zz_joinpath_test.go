package gateway

import "testing"

// Criterion: a base that already carries a version and an incoming path that starts with one
// are the same prefix said twice. OpenCode Go answers 404 for the doubled form, so a request
// through the gateway failed against an address the provider documents.
func TestJoinPathDoesNotDoubleAVersion(t *testing.T) {
	cases := []struct{ base, incoming, want string }{
		{"/inference/go/openai/v1", "/v1/chat/completions", "/inference/go/openai/v1/chat/completions"},
		{"/inference/go/openai/v1", "/v1/messages", "/inference/go/openai/v1/messages"},
		{"/zen/v1", "/v1/chat/completions", "/zen/v1/chat/completions"},
		{"/api/paas/v4", "/v1/chat/completions", "/api/paas/v4/v1/chat/completions"},
		{"/coding", "/v1/chat/completions", "/coding/v1/chat/completions"},
		{"/v1beta", "/v1beta/models/x:generateContent", "/v1beta/models/x:generateContent"},
		{"/v1", "/v1/chat/completions", "/v1/chat/completions"},
		{"/provider", "/v1/chat/completions", "/provider/v1/chat/completions"},
		// An endpoint that happens to start with a v and a digit is not a version.
		{"/api/vending", "/v1/chat/completions", "/api/vending/v1/chat/completions"},
	}
	for _, c := range cases {
		if got := joinPath(c.base, c.incoming); got != c.want {
			t.Errorf("joinPath(%q, %q) = %q, want %q", c.base, c.incoming, got, c.want)
		}
	}
}
