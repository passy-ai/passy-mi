package gateway

import "time"

// withValue attaches what each vendor's traffic was worth at published rates this month.
//
// The number is deliberately per vendor and not per connection: two connections on one account
// spend one plan, and splitting the worth across them would imply each carries its own allowance.
func (s *Server) withValue(providers []planProvider) []planProvider {
	if s.cfg.Ledger == nil {
		return providers
	}
	now := time.Now()
	since := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	for index := range providers {
		var micros int64
		var priced int
		var unpriced int64
		// A plan row is named for the vendor; the ledger records the kind of API the connection
		// speaks. Anthropic is not the name of a subscription, so both spellings are summed.
		for _, name := range ledgerNames(providers[index].Provider) {
			seenMicros, seenPriced, seenUnpriced := s.cfg.Ledger.Value(name, since)
			micros += seenMicros
			priced += seenPriced
			unpriced += seenUnpriced
		}
		// A priced zero is a real answer: a free model costs nothing. It is set anyway, because
		// "we priced it and it is zero" and "we could not price it" must not look alike.
		// Only a real worth is drawn. A priced zero is a true number, but "worth $0.00" beside a
		// subscription that served 55K tokens reads as a broken price, not as a free model.
		if priced > 0 && micros > 0 {
			usd := float64(micros) / 1e6
			providers[index].ValueUSD = &usd
		}
		providers[index].UnpricedTokens = unpriced
	}
	return providers
}

// ledgerNames is every name this vendor's traffic may be recorded under.
func ledgerNames(vendor string) []string {
	names := []string{vendor}
	for kind, mapped := range planVendorAliases {
		if mapped == vendor {
			names = append(names, kind)
		}
	}
	return names
}
