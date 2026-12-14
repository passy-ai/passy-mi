package gateway

import (
	"context"
	"testing"
	"time"

	"strings"

	"github.com/mnfst/llm-gateway/internal/oauth"
)

// criterion: two accounts of the same subscription are two connections, and signing in
// again with one of them refreshes that connection instead of adding a third.
//
// This is the shape the panel promises when it says "add this account": one person can hold
// a work plan and a personal one, both Anthropic, both routing.
func TestTwoAccountsOfOneSubscriptionAreTwoConnections(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{items: map[string]string{}}})
	ctx := context.Background()

	work := oauth.Credential{
		Kind:    oauth.Antigravity,
		Access:  "work-access",
		Refresh: "work-refresh",
		Expires: time.Now().Add(time.Hour),
		Account: "work@example.com",
	}
	personal := oauth.Credential{
		Kind:    oauth.Antigravity,
		Access:  "personal-access",
		Refresh: "personal-refresh",
		Expires: time.Now().Add(time.Hour),
		Account: "me@example.com",
	}

	first, err := srv.storeLogin(ctx, oauth.Antigravity, "Work", work)
	if err != nil {
		t.Fatal(err)
	}
	second, err := srv.storeLogin(ctx, oauth.Antigravity, "Personal", personal)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatal("the second account replaced the first instead of joining it")
	}
	if got := len(srv.cfg.Store.Snapshot().Providers); got != 2 {
		t.Fatalf("providers = %d, want 2", got)
	}

	// Reconnecting the work account is the same connection, refreshed.
	refreshed := work
	refreshed.Access = "work-access-2"
	again, err := srv.storeLogin(ctx, oauth.Antigravity, "Work", refreshed)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID {
		t.Fatalf("reconnect made a new connection: %s vs %s", again.ID, first.ID)
	}
	if got := len(srv.cfg.Store.Snapshot().Providers); got != 2 {
		t.Fatalf("providers after reconnect = %d, want 2", got)
	}

	// And the stored bundle really is the new token, not the old one.
	bundle, err := srv.readSubscription(first.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bundle, "work-access-2") {
		t.Fatalf("bundle = %s, want the refreshed token", bundle)
	}
}

// criterion: the same account signed in twice under the same provider is one connection
// even when the display name differs — the account is the identity.
func TestOneAccountStaysOneConnectionWhateverItIsCalled(t *testing.T) {
	srv := New(Config{Store: loginStore(t), Keys: &loginKeys{items: map[string]string{}}})
	ctx := context.Background()
	credential := oauth.Credential{
		Kind:    oauth.Antigravity,
		Access:  "token",
		Refresh: "refresh",
		Expires: time.Now().Add(time.Hour),
		Account: "me@example.com",
	}

	first, err := srv.storeLogin(ctx, oauth.Antigravity, "Claude Code", credential)
	if err != nil {
		t.Fatal(err)
	}
	second, err := srv.storeLogin(ctx, oauth.Antigravity, "Antigravity", credential)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("two connections for one account: %s and %s", first.ID, second.ID)
	}
}
