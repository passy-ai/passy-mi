package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// nativeTokens are read, never written and never refreshed.
//
// Every reader in this package borrows a credential another application owns. Refreshing
// one would rotate it, and the app that issued it would find itself signed out of its own
// account — the failure this package exists to avoid. So a borrowed token is used exactly
// as found: expired means "expired", which the caller reports as a stale window rather
// than repairing behind the owner's back.
const maxTokenFile = 1 << 20

// readTokenFile reads a small JSON file owned by a CLI, refusing anything that is not a
// regular file of a sane size. The limit is not about token length: a path swapped for a
// device or a bundle must fail closed instead of being slurped into memory.
func readTokenFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("quota: %s is not a regular file", path)
	}
	if info.Size() > maxTokenFile {
		return nil, fmt.Errorf("quota: %s is larger than %d bytes", path, maxTokenFile)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(body) > maxTokenFile {
		return nil, fmt.Errorf("quota: %s changed size while reading", path)
	}
	return body, nil
}

// homeDir is the user's home, or "." when the platform will not say.
func homeDir() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return dir
}

// cleanToken rejects a credential that could not have come from a real login: empty, with
// surrounding whitespace, a control character, or absurdly long. A token that fails this
// is reported as "not signed in" rather than sent upstream and turned into a 401.
func cleanToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", errors.New("quota: no credential")
	}
	if len(token) > 16*1024 {
		return "", errors.New("quota: credential is too long")
	}
	for _, r := range token {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("quota: credential contains a control character")
		}
	}
	return token, nil
}

// jsonField walks a decoded document for one string field. Used where a vendor nests a
// token two or three levels deep and the surrounding object carries unrelated secrets.
func jsonField(body []byte, path ...string) (string, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", err
	}
	for _, key := range path {
		object, ok := doc.(map[string]any)
		if !ok {
			return "", fmt.Errorf("quota: %s is not an object", strings.Join(path, "."))
		}
		doc = object[key]
	}
	value, ok := doc.(string)
	if !ok {
		return "", fmt.Errorf("quota: %s is not a string", strings.Join(path, "."))
	}
	return value, nil
}

// configPath is the only place under home a reader is allowed to look, so a relocating
// environment variable (CODEX_HOME, GEMINI_HOME) can never point a reader at a directory
// the user did not mean to share.
func configPath(elem ...string) string {
	return filepath.Join(append([]string{homeDir()}, elem...)...)
}

// parseTime reads a vendor timestamp in any of the forms their APIs emit: RFC 3339 with or
// without fractional seconds, or a bare epoch in seconds. An unreadable stamp becomes the
// zero time, which the panel renders as "no reset known" rather than as 1970.
func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if at, err := time.Parse(layout, raw); err == nil {
			return at
		}
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
		return time.Unix(seconds, 0)
	}
	return time.Time{}
}
