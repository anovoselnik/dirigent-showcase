package workerapi

import (
	"strings"
	"testing"
)

func TestPromotionPayloadCannotSmuggleAnotherMutation(t *testing.T) {
	proposal := Maintenance{Promotion: "review", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), ExpectedHead: strings.Repeat("b", 40), Branch: "dirigent/issue-61", Body: "Verified review passed"}
	if err := proposal.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Maintenance){
		func(p *Maintenance) { p.Body += "\x00hidden" },
		func(p *Maintenance) { p.HeadSHA = strings.Repeat("c", 40) },
		func(p *Maintenance) { p.WorkflowRunID = "123"; p.RunAttempt = "1" },
		func(p *Maintenance) { p.ThreadID = "PRRT_test"; p.BotLogin = "reviewer[bot]" },
		func(p *Maintenance) {
			p.UpdateStrategy = "rebase"
			p.BaseRef = "main"
			p.UpdatePolicy = strings.Repeat("a", 64)
		},
	} {
		changed := proposal
		change(&changed)
		if changed.Validate() == nil {
			t.Fatalf("unsafe payload accepted: %+v", changed)
		}
	}
}
