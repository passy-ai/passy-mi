package oauth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The shared credential pool.
//
// CLIProxyAPI keeps one file per account in `~/.cli-proxy-api`, and the apps built on it
// (Quotio, AIUsage, VibeProxy) read the same directory. Magpie imports these files directly.
// Writing them means a login made here is usable there, and reading them means an account
// that already exists does not have to be signed in to twice.
//
// The shapes are theirs, not ours: `type` is "claude" or "codex", and the field names are
// the ones their structs unmarshal. Changing a name here breaks somebody else's app that we
// cannot see.

// PoolDir is where the shared pool lives. A directory named by the environment wins, so a
// test (and a person with a second profile) can point it somewhere else.
func PoolDir() string {
	if dir := strings.TrimSpace(os.Getenv("PASSYBAR_CLI_PROXY_DIR")); dir != "" {
		return expandHome(dir)
	}
	return filepath.Join(home(), ".cli-proxy-api")
}

func expandHome(path string) string {
	if path == "~" {
		return home()
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home(), path[2:])
	}
	return path
}

// poolFileName is what CLIProxyAPI calls this account.
//
// Claude names files by organization hash when it has one; we do not parse the organization
// out of the token, and the email-only name is the form CLIProxyAPI still reads (their
// `FindMatchingLegacyCredential`). Codex is always codex-<email>.
func poolFileName(kind Kind, credential Credential) string {
	email := strings.TrimSpace(credential.Account)
	if email == "" {
		email = "account"
	}
	// An address is safe in a file name on this platform except for "/" and NUL, but a
	// "+" in a gmail tag has bitten enough tools that the sanitising is worth the line.
	email = strings.NewReplacer("/", "_", "\x00", "").Replace(email)
	switch kind {
	case ClaudeCode:
		return "claude-" + email + ".json"
	case Codex:
		return "codex-" + email + ".json"
	case Copilot:
		return "copilot-" + email + ".json"
	case Grok:
		return "xai-" + email + ".json"
	case Kimi:
		return "kimi-" + email + ".json"
	case Antigravity:
		return "antigravity-" + email + ".json"
	}
	return string(kind) + "-" + email + ".json"
}

// WritePoolFile stores a login where every tool in this space looks for it.
func WritePoolFile(kind Kind, credential Credential) error {
	if credential.Access == "" {
		return ErrNotFound
	}
	dir := PoolDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload := poolPayload(kind, credential)
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	final := filepath.Join(dir, poolFileName(kind, credential))
	temporary := final + ".tmp"
	if err := os.WriteFile(temporary, body, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, final)
}

// poolPayload is each provider's own schema, verbatim.
func poolPayload(kind Kind, credential Credential) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	expired := ""
	if !credential.Expires.IsZero() {
		expired = credential.Expires.UTC().Format(time.RFC3339)
	}
	switch kind {
	case ClaudeCode:
		return map[string]any{
			"type":          "claude",
			"access_token":  credential.Access,
			"refresh_token": credential.Refresh,
			"email":         credential.Account,
			"expired":       expired,
			"last_refresh":  now,
		}
	case Codex:
		return map[string]any{
			"type":          "codex",
			"access_token":  credential.Access,
			"refresh_token": credential.Refresh,
			"account_id":    credential.AccountID,
			"email":         credential.Account,
			"expired":       expired,
			"last_refresh":  now,
			"plan_type":     credential.Plan,
		}
	}
	return map[string]any{
		"type":          string(kind),
		"access_token":  credential.Access,
		"refresh_token": credential.Refresh,
		"email":         credential.Account,
		"expired":       expired,
		"last_refresh":  now,
	}
}

// PoolFound is one account in the shared pool, as the panel can list it before importing.
type PoolFound struct {
	Kind    Kind      `json:"kind"`
	Path    string    `json:"path"`
	Account string    `json:"account,omitempty"`
	Plan    string    `json:"plan,omitempty"`
	Expires time.Time `json:"expires_at,omitempty"`
}

// Detached... no. ReadPool lists every account another tool has already signed in here.
func ReadPool() []PoolFound {
	dir := PoolDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	found := make([]PoolFound, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		credential, kind, err := readPoolFile(path)
		if err != nil || credential.Access == "" {
			continue
		}
		found = append(found, PoolFound{
			Kind:    kind,
			Path:    path,
			Account: credential.Account,
			Plan:    credential.Plan,
			Expires: credential.Expires,
		})
	}
	return found
}

// ReadPoolFor finds the pool account of one kind, newest first, so a sign-in can import it
// instead of starting a browser tab for an account that is already here.
func ReadPoolFor(kind Kind) (Credential, string, bool) {
	var (
		best     Credential
		bestPath string
		ok       bool
	)
	for _, entry := range ReadPool() {
		if entry.Kind != kind {
			continue
		}
		credential, _, err := readPoolFile(entry.Path)
		if err != nil {
			continue
		}
		if !ok || credential.Expires.After(best.Expires) {
			best, bestPath, ok = credential, entry.Path, true
		}
	}
	return best, bestPath, ok
}

// readPoolFile parses one file, guessing the kind from `type` and falling back to the file
// name prefix for a file written by an older tool that had no `type`.
func readPoolFile(path string) (Credential, Kind, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Credential{}, "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return Credential{}, "", err
	}
	kind := poolKind(strings.TrimSpace(stringValue(doc["type"])))
	if kind == "" {
		base := filepath.Base(path)
		switch {
		case strings.HasPrefix(base, "claude-"):
			kind = ClaudeCode
		case strings.HasPrefix(base, "codex-"):
			kind = Codex
		case strings.HasPrefix(base, "copilot-"):
			kind = Copilot
		case strings.HasPrefix(base, "xai-"):
			kind = Grok
		case strings.HasPrefix(base, "kimi-"):
			kind = Kimi
		case strings.HasPrefix(base, "antigravity-"):
			kind = Antigravity
		}
	}
	credential := Credential{
		Kind:      kind,
		Access:    stringValue(doc["access_token"]),
		Refresh:   stringValue(doc["refresh_token"]),
		Account:   stringValue(doc["email"]),
		AccountID: stringValue(doc["account_id"]),
		Plan:      stringValue(doc["plan_type"]),
		Expires:   parseTime(stringValue(doc["expired"])),
	}
	return credential, kind, nil
}

// poolKind maps the pool's `type` word to this package's kind. They are not the same
// strings: the pool says "claude" and "xai", we say "claude-code" and "xai" for the login
// but Grok for the plan, and a mismatch here is an account that silently never imports.
func poolKind(name string) Kind {
	switch strings.ToLower(name) {
	case "claude", "claude-code":
		return ClaudeCode
	case "codex", "openai":
		return Codex
	case "copilot", "github-copilot":
		return Copilot
	case "xai", "grok":
		return Grok
	case "kimi", "moonshot":
		return Kimi
	case "antigravity":
		return Antigravity
	case "gemini-cli", "gemini":
		return GeminiCLI
	case "meta":
		return Meta
	}
	return ""
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02T15:04:05Z0700"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}
