package githubapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

var ErrPublicationCollision = errors.New("publication branch changed or belongs to another author; preserve it and resolve the branch collision before retrying")

// RecoverPublication preserves all PR content and uses the durable action marker,
// never a branch prefix, as proof of publication. Unpublished scratch commits are
// discarded even when their push succeeded; deletion uses an exact-head lease.
// Other closed pull requests for the branch are history. A published identity
// whose pull request closed is retired once its branch is gone or recreated.
func (p *IssueProvider) RecoverPublication(ctx context.Context, target workerapi.ResourceTarget, identity workerv1.IssuePublication, auth workerapi.EffectAuthorization) (int64, error) {
	owner, _, _ := strings.Cut(target.Repository, "/")
	path := "/repos/" + target.Repository
	query := url.Values{"head": {owner + ":" + identity.Branch}, "state": {"all"}, "per_page": {"100"}}
	var pulls []branchPullRequest
	if _, err := p.request(ctx, "GET", path+"/pulls?"+query.Encode(), auth.Token, nil, &pulls); err != nil {
		return 0, err
	}
	var relevant []branchPullRequest
	for _, pr := range pulls {
		if pr.State == "open" || identity.PullRequestNumber != nil && *identity.PullRequestNumber == pr.Number || strings.Contains(pr.Body, identity.Marker) {
			relevant = append(relevant, pr)
		}
	}
	if len(relevant) > 0 {
		if len(relevant) != 1 {
			return 0, ErrPublicationCollision
		}
		pr := relevant[0]
		known := identity.PullRequestNumber != nil && *identity.PullRequestNumber == pr.Number
		if pr.Number < 1 || pr.Head.Ref != identity.Branch || !strings.EqualFold(pr.Head.Repo.FullName, target.Repository) || (!known && !strings.Contains(pr.Body, identity.Marker)) {
			return 0, ErrPublicationCollision
		}
		if pr.State != "open" && identity.PullRequestNumber != nil {
			return 0, p.retireClosedPublication(ctx, path, identity.Branch, pr, auth)
		}
		if pr.State == "open" {
			if err := auth.Check(ctx); err != nil {
				return 0, err
			}
			if err := p.ensureWatchLabel(ctx, target.Repository, auth); err != nil {
				return 0, err
			}
			if err := auth.Check(ctx); err != nil {
				return 0, err
			}
			var labels []struct {
				Name string `json:"name"`
			}
			if _, err := p.request(ctx, "POST", fmt.Sprintf("%s/issues/%d/labels", path, pr.Number), auth.Token, map[string]any{"labels": []string{"dirigent:watch"}}, &labels); err != nil {
				return 0, err
			}
			watched := false
			for _, label := range labels {
				watched = watched || label.Name == "dirigent:watch"
			}
			if !watched {
				return 0, errors.New("recovered publication watch label was not applied")
			}
			if err := verifyIssueLink(ctx, p.Root, auth.Token, target.Repository, pr.Number, *target.Number); err != nil {
				return 0, err
			}
		}
		return pr.Number, nil
	}
	if identity.PullRequestNumber != nil {
		return 0, ErrPublicationCollision
	}
	head, exists, err := p.branchHead(ctx, path, identity.Branch, auth.Token)
	if err != nil || !exists {
		return 0, err
	}
	if head != identity.HeadSha {
		return 0, ErrPublicationCollision
	}
	if err := auth.Check(ctx); err != nil {
		return 0, err
	}
	if err := DeletePublicationBranch(ctx, p.Workspace, target.Repository, identity.Branch, identity.HeadSha, auth); err != nil {
		return 0, err
	}
	return 0, nil
}

func (p *IssueProvider) retireClosedPublication(ctx context.Context, path, branch string, pr branchPullRequest, auth workerapi.EffectAuthorization) error {
	head, exists, err := p.branchHead(ctx, path, branch, auth.Token)
	if err != nil {
		return err
	}
	if exists && head == pr.Head.SHA {
		return &PublicationConflict{Reason: pr.heldBranchReason(branch)}
	}
	return nil
}
