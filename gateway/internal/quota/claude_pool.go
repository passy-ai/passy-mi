package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// refreshedClaude is the token this process obtained from the pool's refresh token. Held here
// rather than written back, and reused until it is close to expiring.
var refreshedClaude struct {
	mu      sync.Mutex
	token   string
	expires time.Time
}

func refreshClaudePoolToken(refresh string) (string, error) {
	refreshedClaude.mu.Lock()
	defer refreshedClaude.mu.Unlock()
	if refreshedClaude.token != "" && time.Now().Add(2*time.Minute).Before(refreshedClaude.expires) {
		return refreshedClaude.token, nil
	}
	next, err := oauth.Refresh(oauth.Credential{
		Kind:    oauth.ClaudeCode,
		Refresh: refresh,
	})
	if err != nil {
		return "", err
	}
	refreshedClaude.token = next.Access
	refreshedClaude.expires = next.Expires
	return next.Access, nil
}

// claudePoolToken reads a Claude login from the credential pool the CLI proxies share.
//
// The pool at `~/.cli-proxy-api` is written by CLIProxyAPI and by Quotio, which is the same set of
// logins this app imports on its Connections page. A token there is a real Claude Code token; when
// the CLI's own store has none, this is the login the user can see in the panel, so it is the one
// to ask about a plan.
var errNoPoolLogin = errors.New("no Claude login in the pool")

func claudePoolToken() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("no home directory")
	}
	dir := filepath.Join(home, ".cli-proxy-api")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", errors.New("the credential pool is not readable")
	}
	type candidate struct {
		path    string
		token   string
		refresh string
		expires time.Time
	}
	var found []candidate
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc struct {
			Type         string `json:"type"`
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			Expired      string `json:"expired"`
		}
		if json.Unmarshal(body, &doc) != nil {
			continue
		}
		// Only a Claude entry. An Antigravity token is a Google token and would authenticate
		// against the wrong API entirely.
		if !strings.EqualFold(strings.TrimSpace(doc.Type), "claude") || doc.AccessToken == "" {
			continue
		}
		var expires time.Time
		if doc.Expired != "" {
			expires, _ = time.Parse(time.RFC3339, doc.Expired)
		}
		found = append(found, candidate{
			path: path, token: doc.AccessToken, refresh: doc.RefreshToken, expires: expires,
		})
	}
	if len(found) == 0 {
		return "", errNoPoolLogin
	}
	// The freshest first: two seats are two files, and the one that has not expired is the one
	// whose plan the question is about.
	sort.Slice(found, func(i, j int) bool { return found[i].expires.After(found[j].expires) })
	for _, entry := range found {
		// A live token is used as it is. An expired one is refreshed and kept in memory for
		// the rest of the run: the pool file belongs to the CLI proxy that wrote it, and
		// rewriting somebody else's credential store from here is not this app's business.
		if entry.expires.IsZero() || entry.expires.After(time.Now().Add(time.Minute)) {
			return entry.token, nil
		}
		if entry.refresh == "" {
			continue
		}
		token, err := refreshClaudePoolToken(entry.refresh)
		if err == nil && token != "" {
			return token, nil
		}
		return "", fmt.Errorf("claude: the pooled login expired and could not be refreshed: %w", err)
	}
	return "", errNoPoolLogin
}
