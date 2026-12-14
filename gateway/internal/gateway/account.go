package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/mnfst/llm-gateway/internal/oauth"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// accountTTL is how long a looked-up address is trusted before asking again. It is not a
// secret and it does not change, so the only reason to ask twice is a re-login; a long TTL
// keeps the panel's polling from becoming a stream of profile requests.
const accountTTL = 30 * time.Minute

// accountMissTTL is shorter: a lookup that failed (offline, a token the profile endpoint
// does not accept yet) should be retried soon after, but not on every poll.
const accountMissTTL = 2 * time.Minute

type accountEntry struct {
	address string
	at      time.Time
}

var accountCache sync.Map // provider id -> accountEntry

// accountOf answers "whose plan is this connection", for the logins that do not say so
// locally. Claude Code's credential carries a token and a tier, no address, so the only
// source is the provider itself — asked once here and written into the connection, because
// a row that cannot say whose plan it is cannot be told apart from another one.
//
// Best effort throughout: a failure returns the empty string and the connection keeps
// routing, which is what it was doing before anyone asked who it belonged to.
func (s *Server) accountOf(ctx context.Context, provider settings.Provider) string {
	if provider.Account != "" {
		return provider.Account
	}
	if provider.Auth != "oauth" || provider.Login == "" {
		return ""
	}
	if cached, ok := accountCache.Load(provider.ID); ok {
		entry := cached.(accountEntry)
		ttl := accountTTL
		if entry.address == "" {
			ttl = accountMissTTL
		}
		if time.Since(entry.at) < ttl {
			return entry.address
		}
	}

	// The CLI's own credential already knows whose login this is when its account file is
	// present, which is every Mac that has signed in. Asking the network for an address the
	// machine can already read cost six seconds per poll and failed outright on a login whose
	// short-lived token had been cleared, so the local answer is tried first.
	if live, ok := cliCredentialByLogin(provider.Login); ok && live.Account != "" {
		accountCache.Store(provider.ID, accountEntry{address: live.Account, at: time.Now()})
		return live.Account
	}

	lookup, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	credential, err := s.credential(provider)
	if err != nil {
		accountCache.Store(provider.ID, accountEntry{at: time.Now()})
		return ""
	}
	address := oauth.Account(lookup, credential)
	accountCache.Store(provider.ID, accountEntry{address: address, at: time.Now()})
	if address == "" {
		return ""
	}

	// Written down so the next poll — and the tray, and a restart — has it without a call.
	_ = s.cfg.Store.Update(func(doc *settings.Settings) error {
		for i := range doc.Providers {
			if doc.Providers[i].ID == provider.ID && doc.Providers[i].Account == "" {
				doc.Providers[i].Account = address
			}
		}
		return nil
	})
	return address
}

// loginAccount resolves the address behind a login this machine has but has not imported.
//
// The panel asks "whose plan is signed in here" before it offers to connect, and for Claude
// the credential cannot answer. Cached by the access token itself: a refreshed token is a
// new key, and a lookup that has already succeeded never has to succeed twice.
func (s *Server) loginAccount(ctx context.Context, credential oauth.Credential) string {
	if credential.Account != "" {
		return credential.Account
	}
	if credential.Access == "" || credential.Kind != oauth.ClaudeCode {
		return ""
	}
	key := "login:" + credential.Access
	if cached, ok := accountCache.Load(key); ok {
		entry := cached.(accountEntry)
		if time.Since(entry.at) < accountTTL {
			return entry.address
		}
	}
	lookup, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	address := oauth.Account(lookup, credential)
	accountCache.Store(key, accountEntry{address: address, at: time.Now()})
	return address
}
