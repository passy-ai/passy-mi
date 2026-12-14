package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// errNoPoolAccount is what a reader says when its provider has no login in the pool. Each
// reader prefixes it with its own name, so the panel says which plan is missing rather than
// which directory.
var errNoPoolAccount = errors.New("no login in the pool")

// poolLogin is one account the credential pool holds.
type poolLogin struct {
	Token   string
	Account string
	Expires time.Time
}

// poolLoginFor finds one account of a kind in the credential pool the CLI proxies share.
//
// The pool at `~/.cli-proxy-api` is written by CLIProxyAPI and Quotio, and the logins in it are
// the ones this app imports on its Connections page, so it is where a plan's credential lives.
// Nothing here is rewritten: the file belongs to the tool that wrote it, and rotating another
// app's credential signs its owner out — the rule token.go states for every borrowed token.
func poolLoginFor(kind string) (poolLogin, error) {
	dir := oauth.PoolDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return poolLogin{}, errors.New("the credential pool is not readable")
	}
	found := make([]poolLogin, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var doc struct {
			Type        string `json:"type"`
			AccessToken string `json:"access_token"`
			Email       string `json:"email"`
			Expired     string `json:"expired"`
		}
		if json.Unmarshal(body, &doc) != nil {
			continue
		}
		// The type word is the pool's, not ours, and it has to match exactly: a Google token
		// from an antigravity entry and a Claude token are both `access_token` and neither
		// authenticates against the other's API.
		if !strings.EqualFold(strings.TrimSpace(doc.Type), kind) || doc.AccessToken == "" {
			continue
		}
		var expires time.Time
		if doc.Expired != "" {
			expires, _ = time.Parse(time.RFC3339, doc.Expired)
		}
		found = append(found, poolLogin{Token: doc.AccessToken, Account: doc.Email, Expires: expires})
	}
	if len(found) == 0 {
		return poolLogin{}, errNoPoolAccount
	}
	// The freshest first: two seats are two files, and the one that has not expired is the one
	// whose plan the question is about.
	sort.Slice(found, func(i, j int) bool { return found[i].Expires.After(found[j].Expires) })
	for _, login := range found {
		// A live entry is used as it is; an expired one is reported, not repaired. Only the
		// Claude reader rotates a pooled credential, because it is the one whose refresh shape
		// this app already owns.
		if login.Expires.IsZero() || login.Expires.After(time.Now().Add(time.Minute)) {
			return login, nil
		}
	}
	return poolLogin{}, fmt.Errorf("the pooled login expired at %s",
		found[0].Expires.UTC().Format(time.RFC3339))
}
