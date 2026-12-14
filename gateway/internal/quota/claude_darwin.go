//go:build darwin

package quota

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// claudeKeychainService is the item the Claude Code CLI writes on macOS.
const claudeKeychainService = "Claude Code-credentials"

// claudeToken reads the CLI's login in place.
//
// `security` is used rather than the Security framework because the item belongs to
// another application: going through the tool means macOS attributes the read to a
// visible process and asks the user, instead of a background helper silently claiming
// access to someone else's credential.
func claudeToken() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/security",
		"find-generic-password", "-s", claudeKeychainService, "-w").Output()
	if err == nil {
		if token, perr := parseClaudeCredential(out); perr == nil {
			return token, nil
		}
	}
	// The file is what Linux uses, and what a CLI installed outside the app bundle may
	// write; try it before saying there is no login.
	if body, ferr := readTokenFile(configPath(".claude", ".credentials.json")); ferr == nil {
		if token, perr := parseClaudeCredential(body); perr == nil {
			return token, nil
		}
	}

	// The shared pool is where Quotio and CLIProxyAPI keep the same login, and on this machine
	// it is the only place the Claude token exists. Reporting "not signed in" while a working
	// Claude connection sits in the panel was the page contradicting the product.
	token, poolErr := claudePoolToken()
	if poolErr == nil {
		return token, nil
	}
	// The pool's own reason, not a generic sentence: "the CLI is not signed in" was printed
	// while a login existed but its refresh was rate limited, which is the opposite advice.
	if !errors.Is(poolErr, errNoPoolLogin) {
		return "", poolErr
	}
	return "", errors.New("the CLI is not signed in")
}
