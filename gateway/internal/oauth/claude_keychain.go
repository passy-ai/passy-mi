package oauth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// claudeAccountFromConfig reads the signed-in address out of Claude Code's own account file,
// `~/.claude.json`.
//
// The Keychain item carries a token and a plan tier but no address, and on a machine between
// requests the token is empty, so the JWT that would name the account is not there to decode.
// The account file is written at sign-in and kept afterwards: it holds `oauthAccount` with
// `emailAddress`, which is the address every page in the panel shows. Read here rather than
// guessed from a token so "which account is this plan" answers on a Mac whose access token
// has been cleared -- the ordinary state of a CLI that is not running.
//
// It returns "" rather than an error: an address is a nicety, and a machine that has the
// file laid out differently should still show its plan.
func claudeAccountFromConfig() string {
	for _, name := range []string{".claude.json", filepath.Join(".config", "claude", ".claude.json")} {
		data, err := os.ReadFile(filepath.Join(home(), name))
		if err != nil {
			continue
		}
		var doc struct {
			OAuthAccount *struct {
				EmailAddress string `json:"emailAddress"`
			} `json:"oauthAccount"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			continue
		}
		if doc.OAuthAccount != nil && strings.TrimSpace(doc.OAuthAccount.EmailAddress) != "" {
			return strings.TrimSpace(doc.OAuthAccount.EmailAddress)
		}
	}
	return ""
}

// On macOS, Claude Code does not keep its sign-in in a file: it is a login-Keychain item,
// "Claude Code-credentials", account $USER. The Linux file path (~/.claude/.credentials.json)
// only exists when CLAUDE_CONFIG_DIR is set, so a machine that has signed in to the CLI looks
// signed out to a reader that only knows the file.
//
// The item is read through the `security` command rather than through Security.framework, and
// that is deliberate. An item's access list is written when it is created: the tool that made
// it can read it, and a binary whose code signature changes on every build cannot be added to
// that list without a dialog that a headless child has nobody to answer. `security` is the
// identity the item already trusts, so the read succeeds with no prompt — which is the
// difference between "the panel shows your plan" and "the request hangs for two minutes".
//
// Two things go wrong with `security -w` and both are handled rather than ignored: a value the
// tool cannot print as text comes back hex-encoded (decode it), and the read can fail outright
// when the machine is locked (report it as "no login", never as "signed out forever").

const (
	claudeKeychainService = "Claude Code-credentials"
	keychainTimeout       = 10 * time.Second
)

// readClaudeKeychain reads the CLI's login out of the login Keychain. A variable so a test
// can stand in a machine with a clean Keychain: the real one belongs to whoever is running
// the tests, and a test that finds their login is a test of their laptop.
var readClaudeKeychain = func() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keychainTimeout)
	defer cancel()

	args := []string{"find-generic-password", "-s", claudeKeychainService}
	if user := os.Getenv("USER"); user != "" {
		args = append(args, "-a", user)
	}
	args = append(args, "-w")
	out, err := exec.CommandContext(ctx, "security", args...).Output()
	if err != nil {
		// A missing item is not an error worth naming: it is a machine that has not signed in.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return decodeKeychainValue(out), nil
}

// decodeKeychainValue turns what `security -w` printed into the bytes of the secret.
//
// `security` prints hex when it cannot express the value as text — a value holding a newline,
// which a hand-edited or pretty-printed credential file will. Reading that hex as JSON fails
// in a way that looks exactly like a corrupted login, so it is detected rather than assumed
// away.
func decodeKeychainValue(out []byte) []byte {
	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil
	}
	if len(text)%2 == 0 && strings.HasPrefix(text, "7b") { // '{' as the first hex byte
		if decoded, err := hex.DecodeString(text); err == nil && strings.HasPrefix(strings.TrimSpace(string(decoded)), "{") {
			return decoded
		}
	}
	return []byte(text)
}

// claudeCredentials reads whichever of the two places Claude Code keeps a login actually
// exists on this machine: the file when CLAUDE_CONFIG_DIR names one, the Keychain otherwise.
func claudeCredentials() ([]byte, string, error) {
	file := path(ClaudeCode)
	if file != "" {
		if data, err := os.ReadFile(file); err == nil {
			return data, file, nil
		}
	}
	data, err := readClaudeKeychain()
	if err == nil && len(data) > 0 {
		return data, "login Keychain: " + claudeKeychainService, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, "", err
	}
	return nil, "", ErrNotFound
}
