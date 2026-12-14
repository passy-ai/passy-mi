package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: every route that describes or changes this machine answers only the holder of the
// gateway key. The listener is loopback, and loopback is not a boundary: any process running as
// any user on this Mac can connect to it. Before this, /v1/keys answered a bare curl with every
// card name and token, and PATCH /v1/keys/<id>/disable deleted one.
func TestLocalRoutesNeedTheGatewayKey(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", nil)
	key := h.store.Snapshot().GatewayKey
	if key == "" {
		t.Fatal("harness has no gateway key")
	}

	reads := []string{"/v1/usage", "/v1/keys", "/v1/providers", "/v1/catalogue", "/v1/history", "/v1/traces"}
	for _, path := range reads {
		if code := status(t, h.base+path, "", ""); code != http.StatusUnauthorized {
			t.Errorf("GET %s without a key = %d, want 401", path, code)
		}
		if code := status(t, h.base+path, "", key); code == http.StatusUnauthorized {
			t.Errorf("GET %s with the gateway key = 401", path)
		}
	}

	// A write is the one that could spend money or point traces elsewhere.
	if code := status(t, h.base+"/v1/keys", http.MethodPost, ""); code != http.StatusUnauthorized {
		t.Errorf("POST /v1/keys without a key = %d, want 401", code)
	}
}

// Criterion: an agent may still export its own spans. The collector takes a card, because that
// is the credential an agent has, and falls back to the gateway key for a person's own script.
func TestTraceIngestAcceptsACard(t *testing.T) {
	h := newHarness(t, "http://127.0.0.1:1", func(s *settings.Settings) {
		s.Cards = []settings.Card{{
			ID: "card-1", Name: "agent", Token: "me_ingest_card",
		}}
	})

	if code := postTrace(t, h.base, ""); code != http.StatusUnauthorized {
		t.Errorf("trace post without a credential = %d, want 401", code)
	}
	// Not 200: the harness has no collector to forward to, and a refused delivery is a 503.
	// What this test is about is who gets past the door.
	if code := postTrace(t, h.base, "me_ingest_card"); code == http.StatusUnauthorized {
		t.Errorf("trace post with a card was refused")
	}
	if code := postTrace(t, h.base, h.store.Snapshot().GatewayKey); code == http.StatusUnauthorized {
		t.Errorf("trace post with the gateway key was refused")
	}
}

func status(t *testing.T, url, method, key string) int {
	t.Helper()
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequest(method, url, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set(GatewayHeader, key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

func postTrace(t *testing.T, base, key string) int {
	t.Helper()
	body := `{"resourceSpans":[]}`
	req, err := http.NewRequest(http.MethodPost, base+"/v1/traces", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(GatewayHeader, key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return res.StatusCode
}
