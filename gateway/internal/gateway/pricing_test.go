package gateway

import (
	"testing"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// Criterion: a vendor's own price shape is read at the right scale, and a vendor prefix does
// not stop a model from being priced. Both spellings were read as per-million before, which
// priced a Passy request at a millionth of its worth.
func TestPriceShapesAreReadAtTheirOwnScale(t *testing.T) {
	cases := []struct {
		name                 string
		perMillion, perToken string
		want                 float64
	}{
		{"anthropic per million", "10", "", 10},
		{"passy per token", "", "0.00001", 10},
		{"nothing", "", "", 0},
	}
	for _, c := range cases {
		if got := priceOf(c.perMillion, c.perToken, true); got != c.want {
			t.Errorf("%s: priceOf(%q, %q) = %v, want %v", c.name, c.perMillion, c.perToken, got, c.want)
		}
	}
}

// Criterion: a request smaller than a millionth of a dollar is one micro-dollar, not free.
func TestSubMicroRequestIsNotFree(t *testing.T) {
	if got := tokensToMicros(38, 0.03); got != 1 {
		t.Fatalf("tokensToMicros(38, 0.03) = %d, want 1", got)
	}
	if got := tokensToMicros(0, 0); got != 0 {
		t.Fatalf("tokensToMicros(0, 0) = %d, want 0", got)
	}
}

// Criterion: the catalogue's listed id and the id the vendor answered with are the same model.
func TestSameModelIgnoresTheVendorPrefix(t *testing.T) {
	if !sameModel("passy/Mistral-Nemo-Instruct-2407", "mistralai/Mistral-Nemo-Instruct-2407") {
		t.Error("a vendor prefix made the model count as different, so it went unpriced")
	}
	if sameModel("claude-haiku-4-5", "claude-opus-4-5") {
		t.Error("different models matched")
	}
}

// Criterion: an entry only prices the connection that serves it.
func TestEntryServesOnlyItsOwnConnections(t *testing.T) {
	entry := modelEntry{Provider: []providerRef{{ProviderID: "p1", Name: "Passy"}}}
	if !entry.servedBy(settings.Provider{ID: "p1", Name: "Passy"}) {
		t.Error("its own connection was refused")
	}
	if entry.servedBy(settings.Provider{ID: "p2", Name: "Claude Code"}) {
		t.Error("another connection's entry priced this request")
	}
}
