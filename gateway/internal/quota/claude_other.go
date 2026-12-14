//go:build !darwin

package quota

import "errors"

// claudeToken reads the credential file the CLI writes outside macOS. There is no
// Keychain there, so a missing file is the whole answer.
func claudeToken() (string, error) {
	body, err := readTokenFile(configPath(".claude", ".credentials.json"))
	if err != nil {
		return "", errors.New("the CLI is not signed in")
	}
	return parseClaudeCredential(body)
}
