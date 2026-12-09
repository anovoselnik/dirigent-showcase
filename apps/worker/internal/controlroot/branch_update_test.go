package controlroot

import (
	"testing"
)

func TestBranchUpdatePolicyRequiresDeliberateOptIn(t *testing.T) {
	p := Default("https://example.com", 131, "acme/repo")
	if p.Care.BranchUpdate.Effective().Strategy != "manual" {
		t.Fatal("upgrade broadened authority")
	}
	for _, value := range []BranchUpdatePolicy{{Strategy: "auto"}, {Strategy: "merge", Conflicts: "agent"}, {Strategy: "rebase", Conflicts: "agent", MaxAttempts: 11, TimeoutSeconds: 30}, {OwnedPullRequests: []int64{0}}} {
		if value.Validate() == nil {
			t.Fatalf("invalid policy accepted %+v", value)
		}
	}
	good := BranchUpdatePolicy{Strategy: "rebase", Conflicts: "agent", MaxAttempts: 3, TimeoutSeconds: 120, OwnedPullRequests: []int64{131}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	if !good.Owns(131) || good.Owns(132) {
		t.Fatal("ownership escaped explicit list")
	}
	manual := BranchUpdatePolicy{Strategy: "manual", Conflicts: "manual"}
	if (BranchUpdatePolicy{}).Fingerprint() != manual.Fingerprint() {
		t.Fatal("omitted defaults mismatch Rails")
	}
	before := good.Fingerprint()
	good.MaxAttempts++
	if good.Fingerprint() == before {
		t.Fatal("budget is not policy-fenced")
	}
}
