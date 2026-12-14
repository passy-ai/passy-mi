package gateway

import (
	"sort"

	"github.com/mnfst/llm-gateway/internal/quota"
	"github.com/mnfst/llm-gateway/internal/settings"
)

// withObservedQuotas folds the passive snapshots into the plan payload.
//
// A vendor can be unreachable for a usage request (signed out, rate limited, dead refresh token)
// while its own responses still carry the window. Reporting only the requested half made the panel
// say "not reported" about a limit it had been told ten seconds earlier, on the refusal itself.
func (s *Server) withObservedQuotas(providers []planProvider) []planProvider {
	if s.cfg.Store == nil {
		return providers
	}
	snapshot := s.cfg.Store.Snapshot()
	for _, connection := range snapshot.Providers {
		if connection.Auth != "oauth" {
			continue
		}
		windows := s.quotaWindows(connection)
		if len(windows) == 0 {
			continue
		}
		observed, ok := s.quotaFor(connection)
		vendor := vendorKey(connection)

		index := -1
		for at := range providers {
			if providers[at].Provider == vendor {
				index = at
				break
			}
		}
		if index < 0 {
			providers = append(providers, planProvider{Provider: vendor, Account: connection.Account})
			index = len(providers) - 1
		}
		providers[index].Windows = mergeWindows(providers[index].Windows, windows)
		if ok && !observed.ObservedAt.IsZero() {
			providers[index].Observed = observed.ObservedAt.UTC().Format(timeLayout)
		}
	}

	// Every subscription connection gets a row, even when nothing can read it yet. A vendor we
	// have no reader for is not a vendor with no limits: saying "not measured yet" is the honest
	// blank, and it is also the list of what work is left.
	for _, connection := range snapshot.Providers {
		if connection.Auth != "oauth" {
			continue
		}
		vendor := vendorKey(connection)
		if vendor == "" || len(s.quotaWindows(connection)) > 0 {
			continue
		}
		known := false
		for _, provider := range providers {
			if provider.Provider == vendor {
				known = true
				break
			}
		}
		if known {
			continue
		}
		providers = append(providers, planProvider{
			Provider: vendor, Account: connection.Account, Error: "not measured yet",
		})
	}

	sort.SliceStable(providers, func(i, j int) bool { return providers[i].Provider < providers[j].Provider })
	return providers
}

const timeLayout = "2006-01-02T15:04:05Z07:00"

// vendorKey is the vendor a connection belongs to, which is what a plan row is grouped by: two
// connections on one Anthropic account share one five-hour window.
func vendorKey(connection settings.Provider) string {
	kind := connection.Kind
	if kind == "" {
		kind = connection.Name
	}
	// A connection's kind names the API it speaks; a plan row names the vendor that owns the
	// allowance. Anthropic's API is not the name of the subscription, and asking for a plan
	// under "anthropic" produced a "not measured yet" row beside the real Claude one.
	if vendor, ok := planVendorAliases[kind]; ok {
		return vendor
	}
	return kind
}

// planVendorAliases maps the API a connection speaks to the vendor whose plan pays for it.
var planVendorAliases = map[string]string{
	"anthropic": "claude",
	"openai":    "codex",
	"google":    "gemini",
}

// mergeWindows adds the observed windows without duplicating a kind the vendor also reported.
func mergeWindows(existing, observed []quota.Window) []quota.Window {
	seen := make(map[string]bool, len(existing))
	for _, window := range existing {
		seen[window.Kind] = true
	}
	for _, window := range observed {
		if seen[window.Kind] {
			continue
		}
		existing = append(existing, window)
		seen[window.Kind] = true
	}
	return existing
}
