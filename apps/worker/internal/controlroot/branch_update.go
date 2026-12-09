package controlroot

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
)

// BranchUpdatePolicy is opt-in and independent of the final PR merge method.
type BranchUpdatePolicy struct {
	Strategy          string  `toml:"strategy,omitempty" json:"strategy"`
	Conflicts         string  `toml:"conflicts,omitempty" json:"conflicts"`
	MaxAttempts       int     `toml:"max_attempts,omitempty" json:"max_attempts"`
	TimeoutSeconds    int     `toml:"timeout_seconds,omitempty" json:"timeout_seconds"`
	OwnedPullRequests []int64 `toml:"owned_pull_requests,omitempty" json:"-"`
}

func (p BranchUpdatePolicy) Effective() BranchUpdatePolicy {
	if p.Strategy == "" {
		p.Strategy = "manual"
	}
	if p.Conflicts == "" {
		p.Conflicts = "manual"
	}
	return p
}
func (p BranchUpdatePolicy) Validate() error {
	p = p.Effective()
	if !slices.Contains([]string{"manual", "merge", "rebase"}, p.Strategy) || !slices.Contains([]string{"manual", "agent"}, p.Conflicts) {
		return errors.New("branch_update requires strategy manual, merge or rebase and conflicts manual or agent")
	}
	if p.MaxAttempts < 0 || p.MaxAttempts > 10 || p.TimeoutSeconds < 0 || p.TimeoutSeconds > 1800 || p.Conflicts == "agent" && (p.MaxAttempts < 1 || p.TimeoutSeconds < 1) {
		return errors.New("agent conflict resolution requires explicit max_attempts (1–10) and timeout_seconds (1–1800)")
	}
	if len(p.OwnedPullRequests) > 100 {
		return errors.New("owned_pull_requests exceeds 100")
	}
	for _, n := range p.OwnedPullRequests {
		if n < 1 {
			return errors.New("owned_pull_requests requires explicit positive PR numbers")
		}
	}
	return nil
}
func (p BranchUpdatePolicy) Fingerprint() string {
	p = p.Effective()
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%d", p.Strategy, p.Conflicts, p.MaxAttempts, p.TimeoutSeconds))))
}

// RewriteOwned requires distinct coordinator rewrite authority. Publication
// provenance replaces local per-number attestation only in automatic projects.
func (p BranchUpdatePolicy) RewriteOwned(number int64, automatic bool, publicationBranch, branch string) bool {
	return automatic && publicationBranch != "" && publicationBranch == branch || p.Owns(number)
}
func (p BranchUpdatePolicy) Owns(number int64) bool {
	return slices.Contains(p.OwnedPullRequests, number)
}
