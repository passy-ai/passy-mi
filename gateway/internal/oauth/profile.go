package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// claudeProfileURL answers "whose plan is this token spending". It is the same endpoint the
// Claude Code CLI opens its account page with, and the only place a Keychain login says who
// it belongs to: the credential JSON carries an access token and a subscription tier, no
// address. That is why two Claude logins used to be indistinguishable in the panel.
var claudeProfileURL = "https://api.anthropic.com/api/oauth/profile"

// claudeProfile is the part of that answer worth keeping.
type claudeProfile struct {
	Account struct {
		Email    string `json:"email"`
		FullName string `json:"full_name"`
	} `json:"account"`
}

// Account asks the provider who a credential belongs to, for the logins that do not say
// locally. It is a lookup, never a repair: a failure returns the empty string, because a
// connection whose email could not be read still routes traffic.
func Account(ctx context.Context, credential Credential) string {
	if credential.Account != "" {
		return credential.Account
	}
	if credential.Kind != ClaudeCode || credential.Access == "" {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeProfileURL, nil)
	if err != nil {
		return ""
	}
	Headers(req, credential)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	var profile claudeProfile
	if err := json.NewDecoder(res.Body).Decode(&profile); err != nil {
		return ""
	}
	return profile.Account.Email
}

// AccountFor is Account with its error kept, for the import path where a person is waiting
// and a failure is worth a log line. Everything else calls Account.
func AccountFor(ctx context.Context, credential Credential) (string, error) {
	if credential.Account != "" {
		return credential.Account, nil
	}
	if credential.Kind != ClaudeCode || credential.Access == "" {
		return "", fmt.Errorf("this login does not name an account")
	}
	address := Account(ctx, credential)
	if address == "" {
		return "", fmt.Errorf("the account behind this login could not be read")
	}
	return address, nil
}
