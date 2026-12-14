package quota

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writePoolEntry puts one account into a temporary pool. The pool is another tool's directory,
// so a test points the same environment variable the app's pool reader honours at a directory
// of its own: nothing here reads the real ~/.cli-proxy-api.
func writePoolEntry(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func poolStamp(t *testing.T, at time.Time) string {
	t.Helper()
	return at.UTC().Format(time.RFC3339)
}

// Two seats of one provider are two files, and the one that has not expired is the one whose
// plan the question is about. Entries of another type are a different API's credentials.
func TestPoolLoginForPicksTheFreshestLiveEntry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", dir)
	writePoolEntry(t, dir, "cursor-old.json",
		`{"type":"cursor","access_token":"old-token","expired":"`+poolStamp(t, time.Now().Add(-time.Hour))+`"}`)
	writePoolEntry(t, dir, "cursor-new.json",
		`{"type":"cursor","access_token":"new-token","email":"new@example.com","expired":"`+poolStamp(t, time.Now().Add(24*time.Hour))+`"}`)
	writePoolEntry(t, dir, "claude-account.json",
		`{"type":"claude","access_token":"claude-token","expired":"`+poolStamp(t, time.Now().Add(48*time.Hour))+`"}`)

	login, err := poolLoginFor("cursor")
	if err != nil {
		t.Fatal(err)
	}
	if login.Token != "new-token" {
		t.Fatalf("token = %q, want the live entry", login.Token)
	}
	if login.Account != "new@example.com" {
		t.Fatalf("account = %q", login.Account)
	}
}

// Criterion: a provider with no login says so in one sentence, and names itself. A bare "no
// credential" would leave a person guessing which plan the panel is missing.
func TestPoolLoginForMissingKindNamesItsProvider(t *testing.T) {
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", t.TempDir())
	_, err := antigravityToken()
	if err == nil || !strings.Contains(err.Error(), "antigravity: no login in the pool") {
		t.Fatalf("err = %v, want antigravity: no login in the pool", err)
	}
}

// Criterion: an expired entry is reported, never refreshed. Rotating another app's credential
// is what signs its owner out of their own tool.
func TestPoolLoginForReportsAnExpiredEntry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", dir)
	expired := time.Now().Add(-time.Hour)
	writePoolEntry(t, dir, "kiro-account.json",
		`{"type":"kiro","access_token":"dead-token","expired":"`+poolStamp(t, expired)+`"}`)
	_, err := poolLoginFor("kiro")
	if err == nil || !strings.Contains(err.Error(), "expired at") {
		t.Fatalf("err = %v, want an expiry message", err)
	}
}
