package githubapi

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// currentBase bypasses the PR's cached base SHA and reads its actual target ref.
func (r *Revalidator) currentBase(ctx context.Context, repository, ref string) (string, error) {
	if !safeMaintenanceBranch(ref) {
		return "", errors.New("invalid PR target ref")
	}
	owner, repo, _, err := pullRequestTarget(workerapi.ResourceTarget{Repository: repository, Kind: "pull_request", Number: int64Pointer(1)})
	if err != nil {
		return "", err
	}
	var result struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := r.get(ctx, []string{"repos", owner, repo, "git", "ref", "heads", ref}, &result); err != nil {
		return "", err
	}
	if !fullSHA(result.Object.SHA) {
		return "", errors.New("target ref did not identify a commit")
	}
	return result.Object.SHA, nil
}
func int64Pointer(n int64) *int64 { return &n }

// BranchUpdatePreflight is read-only. Incompatible or unreadable protection is
// an actionable handoff, never a reason to change strategy or repository rules.
func (p *MaintenanceProvider) BranchUpdatePreflight(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, token string) error {
	if p.CheckLocalPolicy != nil {
		if err := p.CheckLocalPolicy(); err != nil {
			return err
		}
	}
	if !t.BranchUpdateAllowed {
		return maintenanceDenied("Rails branch-update authority is unavailable; check effect kind, allowed PRs and preview evidence")
	}
	if t.BranchUpdatePolicy != m.UpdatePolicy || p.BranchUpdate.Fingerprint() != m.UpdatePolicy || p.BranchUpdate.Effective().Strategy != m.UpdateStrategy {
		return maintenanceDenied("worker session and claimed branch-update policies differ; restart the worker")
	}
	if m.UpdateStrategy == "rebase" && (!t.BranchOwned || t.Number == nil || !p.BranchUpdate.RewriteOwned(*t.Number, p.Policy.AutomaticOwned, t.CareBranch(), m.Branch)) {
		return maintenanceDenied("rebase requires durable publication ownership or explicit Rails and local adoption")
	}
	helper, err := p.helper()
	if err != nil {
		return err
	}
	r := &Revalidator{apiRoot: helper.apiRoot, client: helper.client, token: token}
	pr, err := p.readPR(ctx, t, token)
	if err != nil {
		return err
	}
	if err := p.validatePR(t, m, pr); err != nil {
		return err
	}
	if pr.Base.Ref != m.BaseRef || pr.Base.SHA != m.BaseSHA || pr.Head.SHA != m.ExpectedHead {
		return ErrStaleResource
	}
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return err
	}
	var branch struct {
		Protected bool `json:"protected"`
	}
	if err := r.get(ctx, []string{"repos", owner, repo, "branches", m.Branch}, &branch); err != nil {
		return err
	}
	if branch.Protected {
		var protection struct {
			Linear struct {
				Enabled bool `json:"enabled"`
			} `json:"required_linear_history"`
			Force *struct {
				Enabled bool `json:"enabled"`
			} `json:"allow_force_pushes"`
		}
		if err := r.get(ctx, []string{"repos", owner, repo, "branches", m.Branch, "protection"}, &protection); err != nil {
			return maintenanceDenied("cannot verify branch protection; grant read access or use manual updates")
		}
		if m.UpdateStrategy == "merge" && protection.Linear.Enabled {
			return maintenanceDenied("head branch requires linear history; choose a compatible explicit policy or manual updates")
		}
		if m.UpdateStrategy == "rebase" && (protection.Force == nil || !protection.Force.Enabled) {
			return maintenanceDenied("head branch protection prohibits history rewrites; use manual updates")
		}
	}
	for page := 1; page <= 10; page++ {
		var rules []struct {
			Type string `json:"type"`
		}
		if err := r.getWithQuery(ctx, []string{"repos", owner, repo, "rules", "branches", m.Branch}, url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}, &rules); err != nil {
			return maintenanceDenied("cannot verify branch rules; inspect protection or choose manual updates")
		}
		for _, rule := range rules {
			if rule.Type == "required_linear_history" && m.UpdateStrategy == "merge" || rule.Type == "non_fast_forward" && m.UpdateStrategy == "rebase" || rule.Type == "update" {
				return maintenanceDenied("head branch rules prohibit the configured update strategy; use manual updates or configure a compatible policy")
			}
		}
		if len(rules) < 100 {
			return nil
		}
	}
	return maintenanceDenied("branch rules exceed bounded inspection")
}
