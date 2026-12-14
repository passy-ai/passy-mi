package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mnfst/llm-gateway/internal/otlp"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// tracingServer is a gateway with a collector key already stored, so a probe has something
// to send.
func tracingServer(t *testing.T) *Server {
	t.Helper()
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{items: map[string]string{collectorAccount: "lmnr-key"}}})
	return srv
}

func testCollector(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Criterion: two collectors, one key, and the card filter survives the round trip. This is
// the whole feature: a personal trace and a shared one from the same traffic.
func TestTraceSinksRoundTrip(t *testing.T) {
	personal := testCollector(t)
	work := testCollector(t)
	srv := tracingServer(t)

	body := `{"sinks":[
		{"name":"Mine","endpoint":"` + personal.URL + `","enabled":true},
		{"name":"Work","endpoint":"` + work.URL + `","enabled":true,"cards":["c-work"]}
	]}`
	recorder := httptest.NewRecorder()
	srv.traceSinks(recorder, httptest.NewRequest(http.MethodPut, "/v1/traces/sinks", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("put status = %d: %s", recorder.Code, recorder.Body)
	}

	read := httptest.NewRecorder()
	srv.traceSinks(read, httptest.NewRequest(http.MethodGet, "/v1/traces/sinks", nil))
	var out struct {
		Data []struct {
			ID       string   `json:"id"`
			Name     string   `json:"name"`
			Endpoint string   `json:"endpoint"`
			Enabled  bool     `json:"enabled"`
			Cards    []string `json:"cards"`
		} `json:"data"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 2 {
		t.Fatalf("sinks = %+v", out.Data)
	}
	if out.Data[0].ID == "" || out.Data[1].ID == "" {
		t.Fatalf("a sink without an id cannot be addressed: %+v", out.Data)
	}
	if len(out.Data[1].Cards) != 1 || out.Data[1].Cards[0] != "c-work" {
		t.Fatalf("card filter = %+v", out.Data[1].Cards)
	}
	if !out.Data[0].Enabled || !out.Data[1].Enabled {
		t.Fatalf("enabled = %+v", out.Data)
	}

	// A sink with no endpoint is dropped, not stored as a black hole.
	bad := httptest.NewRecorder()
	srv.traceSinks(bad, httptest.NewRequest(http.MethodPut, "/v1/traces/sinks", strings.NewReader(`{"sinks":[{"name":"Empty","endpoint":""}]}`)))
	if bad.Code != http.StatusOK {
		t.Fatalf("status = %d", bad.Code)
	}
	if got := srv.cfg.Store.Snapshot().Tracing.EffectiveSinks(); len(got) != 0 {
		t.Fatalf("sinks = %+v, want none", got)
	}
}

// Criterion: the probe reports whether the collector answered — it is the only way to know
// an endpoint and a key are right before real traffic depends on them.
func TestTraceProbeReachesEveryEnabledSink(t *testing.T) {
	personal := testCollector(t)
	work := testCollector(t)
	srv := tracingServer(t)
	srv.cfg.Spans = otlp.New(srv.cfg.Store, srv.collectorKey, func(string) {})

	if err := srv.cfg.Store.Update(func(doc *settings.Settings) error {
		doc.Tracing = doc.Tracing.WithSinks([]settings.Sink{
			{ID: "mine", Name: "Mine", Endpoint: personal.URL, Enabled: true},
			{ID: "work", Name: "Work", Endpoint: work.URL, Enabled: true},
			{ID: "off", Name: "Off", Endpoint: "http://127.0.0.1:1/v1/traces", Enabled: false},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	srv.testTraceExport(recorder, httptest.NewRequest(http.MethodPost, "/v1/traces/export/test", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), `"sinks":2`) {
		t.Fatalf("body = %s: the disabled sink must not be probed", recorder.Body)
	}
}

// Criterion: a key is not a precondition. A collector on this Mac, and a pass-through
// endpoint that authenticates upstream, take a bare OTLP POST; refusing to probe them made
// the endpoints that need a key least the ones the button would not test.
func TestTraceProbeWorksWithoutAKey(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{}})
	recorder := httptest.NewRecorder()
	srv.testTraceExport(recorder, httptest.NewRequest(http.MethodPost, "/v1/traces/export/test", nil))
	if recorder.Code == http.StatusBadRequest {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
}
