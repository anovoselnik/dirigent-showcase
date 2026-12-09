package agenthost

import (
	"strings"
	"testing"
)

func TestCareContractAcceptsMultilingualTextAndRejectsForbiddenProposals(t *testing.T) {
	result := CareResult{SchemaVersion: 1, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), Outcome: "blocked", Findings: []string{strings.Repeat("é", 200)}, Evidence: []CareEvidence{}, Proposals: []CareProposal{}, Verification: []string{}, Handoff: strings.Repeat("界", 400)}
	if err := result.Validate(); err != nil {
		t.Fatalf("valid multilingual output rejected: %v", err)
	}
	result.Proposals = []CareProposal{{Kind: "merge", Disposition: "none", Target: "44", Body: "merge"}}
	if err := result.Validate(); err == nil {
		t.Fatal("forbidden proposal accepted")
	}
	result.Proposals = []CareProposal{}
	result.Findings = []string{strings.Repeat("é", 301)}
	if err := result.Validate(); err == nil {
		t.Fatal("oversized multilingual output accepted")
	}
}
