package quota

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The shape the AWS SDK hands the Kiro client: a breakdown list, one entry per counted
// resource, with the SDK's own field names for the cap and for what has been drawn.
const kiroUsageBody = `{
  "usageBreakdownList": [
    {"resourceType": "AGENTIC_REQUEST", "currentUsage": 12, "usageLimit": 100, "unit": "REQUEST", "nextResetDate": "2026-12-02T00:00:00Z"},
    {"resourceType": "TOKENS", "currentUsage": 5000, "usageLimit": 20000, "unit": "TOKENS", "nextResetDate": "2026-12-02T00:00:00Z"}
  ],
  "subscriptionInfo": {"subscriptionTitle": "KIRO PRO"}
}`

func kiroFixture(t *testing.T, body string) *KiroReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/getUsageLimits" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		// The route's own words for the client and the resource it counts, plus the header the
		// service reads the client family from.
		query := r.URL.Query()
		if query.Get("isEmailRequired") != "true" || query.Get("origin") != "AI_EDITOR" ||
			query.Get("resourceType") != "AGENTIC_REQUEST" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer kiro-token" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("x-amz-user-agent"); got != kiroUserAgent {
			t.Errorf("x-amz-user-agent = %q", got)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &KiroReader{
		Token:  func() (string, error) { return "kiro-token", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Client: srv.Client(),
	}
}

func TestKiroReadsEveryBreakdownEntry(t *testing.T) {
	windows, err := kiroFixture(t, kiroUsageBody).Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].Kind != "AGENTIC_REQUEST" || windows[0].Used != 12 || windows[0].Limit != 100 {
		t.Fatalf("first window = %+v", windows[0])
	}
	// A bucket that names itself a token count is reported as tokens: calling it requests
	// would compare it with a number of a different size.
	if windows[1].Unit != UnitTokens || windows[1].Used != 5000 || windows[1].Limit != 20000 {
		t.Fatalf("token window = %+v", windows[1])
	}
	if want := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC); !windows[0].ResetsAt.Equal(want) {
		t.Fatalf("resets at %v, want %v", windows[0].ResetsAt, want)
	}
}

// Criterion: a refusal that arrives with a 200 is not an empty plan. The reader names the keys
// it saw so the next person can map them.
func TestKiroUnexpectedShapeNamesTheKeys(t *testing.T) {
	_, err := kiroFixture(t, `{"message":"Unauthorized","__type":"AccessDeniedException"}`).Windows()
	if err == nil || !strings.Contains(err.Error(), "keys [__type, message]") {
		t.Fatalf("err = %v, want the observed keys", err)
	}
}
