package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// deviceFake stands in for a provider's sign-in server: the first poll is pending, the
// second hands back a credential. Returning a credential is the only thing the gateway
// cares about, so the fake skips the wire entirely.
type deviceFake struct{ polls int }

func (f *deviceFake) start(context.Context, oauth.Kind) (oauth.DeviceStart, error) {
	return oauth.DeviceStart{
		Kind:       oauth.Copilot,
		DeviceCode: "dev-1",
		UserCode:   "ABCD-1234",
		VerifyURL:  "https://github.com/login/device",
		Interval:   5 * time.Second,
		Expires:    time.Minute,
		TokenURL:   "https://example.test/token",
	}, nil
}

func (f *deviceFake) poll(context.Context, oauth.DeviceStart) (oauth.Credential, error) {
	f.polls++
	if f.polls == 1 {
		return oauth.Credential{}, oauth.ErrDevicePending
	}
	return oauth.Credential{
		Kind:    oauth.Copilot,
		Access:  "copilot-token",
		Refresh: "gho_github",
		Account: "octocat",
		Expires: time.Now().Add(time.Hour),
	}, nil
}

func deviceServer(t *testing.T, fake *deviceFake) *Server {
	t.Helper()
	savedStart, savedPoll := startDeviceFlow, pollDeviceFlow
	t.Cleanup(func() { startDeviceFlow, pollDeviceFlow = savedStart, savedPoll })
	startDeviceFlow = fake.start
	pollDeviceFlow = fake.poll
	return New(Config{Store: loginStore(t), Keys: &loginKeys{}})
}

// Criterion: a device sign-in the panel starts ends as an ordinary connection — the same
// row, the same Keychain entry, the same account field as one imported from a CLI.
func TestDeviceSignInBecomesAConnection(t *testing.T) {
	srv := deviceServer(t, &deviceFake{})

	recorder := httptest.NewRecorder()
	srv.startDevice(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/device", strings.NewReader(`{"provider":"copilot"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("start status = %d: %s", recorder.Code, recorder.Body)
	}
	var started struct {
		Data struct {
			Session  string `json:"session"`
			UserCode string `json:"user_code"`
			Verify   string `json:"verify_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.Data.Session == "" || started.Data.UserCode != "ABCD-1234" || started.Data.Verify == "" {
		t.Fatalf("start body = %s", recorder.Body)
	}

	poll := func() map[string]any {
		body := strings.NewReader(`{"session":"` + started.Data.Session + `"}`)
		rec := httptest.NewRecorder()
		srv.pollDevice(rec, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/device/poll", body))
		if rec.Code != http.StatusOK {
			t.Fatalf("poll status = %d: %s", rec.Code, rec.Body)
		}
		var out struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}

	if first := poll(); first["status"] != "pending" {
		t.Fatalf("first poll = %v", first)
	}
	done := poll()
	if done["status"] != "done" {
		t.Fatalf("second poll = %v", done)
	}
	if done["account"] != "octocat" {
		t.Fatalf("account = %v", done["account"])
	}

	doc := srv.cfg.Store.Snapshot()
	if len(doc.Providers) != 1 {
		t.Fatalf("providers = %d", len(doc.Providers))
	}
	provider := doc.Providers[0]
	if provider.Login != string(oauth.Copilot) || provider.Auth != "oauth" || provider.Account != "octocat" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.BaseURL != "https://api.githubcopilot.com" {
		t.Fatalf("base url = %q", provider.BaseURL)
	}
	if provider.Kind != "copilot" {
		t.Fatalf("kind = %q", provider.Kind)
	}

	// Polling after success must not write a second connection: a panel that polls one
	// more time is normal, and a duplicate row would spend the same plan twice.
	if again := poll(); again["status"] != "done" {
		t.Fatalf("third poll = %v", again)
	}
	if count := len(srv.cfg.Store.Snapshot().Providers); count != 1 {
		t.Fatalf("providers after third poll = %d", count)
	}
}

// Criterion: the session is the only handle. A poll for a session that never started must
// say so rather than start a second sign-in.
func TestDevicePollRefusesAnUnknownSession(t *testing.T) {
	srv := deviceServer(t, &deviceFake{})
	recorder := httptest.NewRecorder()
	srv.pollDevice(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/device/poll", strings.NewReader(`{"session":"nope"}`)))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
}

// Criterion: a row with no device flow is refused at the door, so the panel never shows a
// code that no provider is waiting for.
func TestDeviceSignInRefusesARowWithNoFlow(t *testing.T) {
	srv := deviceServer(t, &deviceFake{})
	recorder := httptest.NewRecorder()
	srv.startDevice(recorder, httptest.NewRequest(http.MethodPost, "/v1/providers/oauth/device", strings.NewReader(`{"provider":"anthropic"}`)))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
}
