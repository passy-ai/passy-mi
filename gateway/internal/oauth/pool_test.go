package oauth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The pool is a compatibility surface: if we write a file another tool cannot read, the
// sign-in worked here and nowhere else. So the round trip goes through the same reader the
// import path uses.
func TestWritePoolFileIsReadableBack(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", dir)

	credential := Credential{
		Kind:      Codex,
		Access:    "access-1",
		Refresh:   "refresh-1",
		Account:   "me@example.dog",
		AccountID: "acct-9",
		Plan:      "pro",
		Expires:   time.Now().Add(time.Hour).UTC().Truncate(time.Second),
	}
	if err := WritePoolFile(Codex, credential); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "codex-me@example.dog.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the file is not where CLIProxyAPI looks: %v", err)
	}
	// Another app's credential file is nobody else's to read.
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %o, want 600", mode)
	}

	read, _, err := readPoolFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if read.Access != "access-1" || read.Refresh != "refresh-1" {
		t.Fatalf("tokens = %q / %q", read.Access, read.Refresh)
	}
	if read.Account != "me@example.dog" || read.AccountID != "acct-9" || read.Plan != "pro" {
		t.Fatalf("account = %+v", read)
	}
	if !read.Expires.Equal(credential.Expires) {
		t.Fatalf("expires = %v, want %v", read.Expires, credential.Expires)
	}

	// And the import lookup finds it by the kind the connection asks for.
	if _, _, ok := ReadPoolFor(Codex); !ok {
		t.Fatal("ReadPoolFor did not find the file it just wrote")
	}
	if _, _, ok := ReadPoolFor(ClaudeCode); ok {
		t.Fatal("a codex file was offered for claude")
	}
}

// A pool file another tool wrote, in the legacy shape: `type` present but no account_id,
// and a name with no org hash.
func TestReadPoolAcceptsAFileAnotherToolWrote(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASSYBAR_CLI_PROXY_DIR", dir)
	body := `{"type":"claude","access_token":"a","refresh_token":"r","email":"x@y.z","expired":"2099-01-01T00:00:00Z","last_refresh":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "claude-x@y.z.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	credential, path, ok := ReadPoolFor(ClaudeCode)
	if !ok {
		t.Fatal("not found")
	}
	if credential.Kind != ClaudeCode || credential.Account != "x@y.z" || path == "" {
		t.Fatalf("credential = %+v", credential)
	}
}
