package oauth

import (
	"errors"
	"strings"
	"time"
)

// A Claude setup token is a subscription credential that is not a login.
//
// `claude setup-token` prints a long-lived bearer (`sk-ant-oat...`) for a machine that
// cannot finish a browser sign-in: a locked-down network, a headless box, a second account
// beside the one already signed in. It is not an OAuth credential and must never be sent to
// the token endpoint — Claude Code does not refresh it, it expires when the provider says
// so and is replaced by running the command again.
//
// Stored apart for that reason: a refresh attempt on it would fail with "no refresh token"
// at the one moment a request needed to work.
const setupTokenPrefix = "sk-ant-oat"

// Mode names the kind of credential a login produced. Empty is an ordinary OAuth login.
const (
	ModeSetupToken = "setup-token"
)

// SetupToken turns a pasted token into a credential, refusing anything that is not one
// before it is stored and reported as a working connection.
func SetupToken(token string) (Credential, error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return Credential{}, errors.New("that token is empty")
	}
	if !strings.HasPrefix(trimmed, setupTokenPrefix) {
		return Credential{}, errors.New("that is not a Claude setup token; they start with " + setupTokenPrefix)
	}
	return Credential{
		Kind:    ClaudeCode,
		Access:  trimmed,
		Mode:    ModeSetupToken,
		Expires: time.Time{},
	}, nil
}

// IsSetupToken reports whether a credential is one, so the refresh path can leave it alone.
func (c Credential) IsSetupToken() bool { return c.Mode == ModeSetupToken }
