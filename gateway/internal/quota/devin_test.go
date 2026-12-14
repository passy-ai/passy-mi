package quota

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// devinFixture builds the binary reply the vendor sends: user_status (field 1) carrying the email
// (7) and a plan status (13) whose 14/15 are the remaining percentages and 17/18 the reset stamps.
func devinFixture(daily, weekly int64, dailyReset, weeklyReset int64) []byte {
	var plan []byte
	plan = protowire.AppendTag(plan, 14, protowire.VarintType)
	plan = protowire.AppendVarint(plan, uint64(daily))
	plan = protowire.AppendTag(plan, 15, protowire.VarintType)
	plan = protowire.AppendVarint(plan, uint64(weekly))
	plan = protowire.AppendTag(plan, 17, protowire.VarintType)
	plan = protowire.AppendVarint(plan, uint64(dailyReset))
	plan = protowire.AppendTag(plan, 18, protowire.VarintType)
	plan = protowire.AppendVarint(plan, uint64(weeklyReset))

	var user []byte
	user = protowire.AppendTag(user, 7, protowire.BytesType)
	user = protowire.AppendString(user, "someone@example.com")
	user = protowire.AppendTag(user, 13, protowire.BytesType)
	user = protowire.AppendBytes(user, plan)

	var out []byte
	out = protowire.AppendTag(out, 1, protowire.BytesType)
	return protowire.AppendBytes(out, user)
}

// Criterion: Devin reports a daily and a weekly quota that are already the two windows this app
// draws, so the adapter must not invent a shape or a span.
func TestDevinReportsDailyAndWeekly(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	daily := now.Add(6 * time.Hour).Unix()
	weekly := now.Add(96 * time.Hour).Unix()
	body := devinFixture(38, 82, daily, weekly)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/proto" {
			t.Errorf("content type = %q, want application/proto", r.Header.Get("Content-Type"))
		}
		if r.Header.Get("Authorization") != "Basic tok-tok" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	reader := &DevinReader{
		Token:  func() (string, error) { return "tok", nil },
		Base:   srv.URL,
		Now:    func() time.Time { return now },
		Client: srv.Client(),
	}
	windows, err := reader.Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %d, want 2", len(windows))
	}
	if windows[0].Kind != "daily" || windows[0].Used != 62 {
		t.Fatalf("daily = %+v, want 62%% used", windows[0])
	}
	if windows[1].Kind != "weekly" || windows[1].Used != 18 {
		t.Fatalf("weekly = %+v, want 18%% used", windows[1])
	}
	if !windows[0].ResetsAt.Equal(time.Unix(daily, 0).UTC()) {
		t.Fatalf("daily reset = %v", windows[0].ResetsAt)
	}
	if !windows[1].ResetsAt.Equal(time.Unix(weekly, 0).UTC()) {
		t.Fatalf("weekly reset = %v", windows[1].ResetsAt)
	}
}

// The request has to carry the session token inside the nested client message, not only in the
// header: a body without it answered 401 during development.
func TestDevinRequestCarriesTheToken(t *testing.T) {
	body := devinStatusRequest("secret-token", "fingerprint")
	if !bytes.Contains(body, []byte("secret-token")) {
		t.Fatal("request body does not contain the token")
	}
	if !bytes.Contains(body, []byte("fingerprint")) {
		t.Fatal("request body does not contain the fingerprint")
	}
	// Field 1 must be a length-delimited message, otherwise the server reads a different call.
	if num, wireType, _ := protowire.ConsumeTag(body); num != 1 || wireType != protowire.BytesType {
		t.Fatalf("first field = %d/%d, want 1/BytesType", num, wireType)
	}
}
