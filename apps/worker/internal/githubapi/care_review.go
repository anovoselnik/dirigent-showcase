package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

var ErrIncompleteCareReview = errors.New("complete review context is unavailable")

// CareReview is complete, head/base-fenced review evidence for one care turn.
// It is local context, not a new coordinator projection or mutation authority.
type CareReview struct {
	HeadSHA           string  `json:"head_sha"`
	BaseSHA           string  `json:"base_sha"`
	Decision          *string `json:"review_decision"`
	ApprovalRequired  bool    `json:"approval_required"`
	UnresolvedThreads int     `json:"unresolved_threads"`
	MergeState        string  `json:"merge_state"`
}

func (r *CareReview) Ready(head, base string) bool {
	if r == nil || r.HeadSHA != head || r.BaseSHA != base || r.MergeState != "CLEAN" || r.UnresolvedThreads != 0 {
		return false
	}
	return r.Decision != nil && *r.Decision == "APPROVED" || r.Decision == nil && !r.ApprovalRequired
}

// ReviewReady excludes human approval: promotion requests that later decision.
func (r *CareReview) ReviewReady(head, base string) bool {
	if r == nil || r.HeadSHA != head || r.BaseSHA != base || r.UnresolvedThreads != 0 {
		return false
	}
	if r.MergeState != "CLEAN" && r.MergeState != "DRAFT" && r.MergeState != "BLOCKED" {
		return false
	}
	return r.Decision == nil || *r.Decision == "APPROVED" || *r.Decision == "REVIEW_REQUIRED"
}

func (s PullRequestObservation) ReviewReady() bool {
	return s.Mergeable != nil && *s.Mergeable && (s.MergeState == "clean" || s.MergeState == "draft" || s.MergeState == "blocked") && s.Checks.Failed == 0 && s.Checks.Pending == 0 && s.Reviews.ChangesRequested == 0 && s.CareReview.ReviewReady(s.HeadSHA, s.BaseSHA)
}

// RevalidateReadiness refreshes check/review state, which can change without a
// new commit, immediately before the fenced coordinator outcome is reported.
func (o *Observer) RevalidateReadiness(ctx context.Context, target workerapi.ResourceTarget, head, base string) error {
	current, err := o.Observe(ctx, target)
	if err != nil {
		return err
	}
	if current.HeadSHA != head || current.BaseSHA != base || current.Draft || current.Mergeable == nil || !*current.Mergeable || current.MergeState != "clean" || current.Checks.Failed > 0 || current.Checks.Pending > 0 || current.Reviews.ChangesRequested > 0 {
		return ErrStaleResource
	}
	review, err := o.CareReview(ctx, target, head, base)
	if err != nil {
		return err
	}
	if !review.Ready(head, base) {
		return ErrStaleResource
	}
	return nil
}

func (o *Observer) CareReview(ctx context.Context, target workerapi.ResourceTarget, head, base string) (*CareReview, error) {
	owner, repo, number, err := pullRequestTarget(target)
	if err != nil {
		return nil, err
	}
	type reviewPage struct {
		Repository struct {
			PR *struct {
				Head       string  `json:"headRefOid"`
				Base       string  `json:"baseRefOid"`
				State      string  `json:"state"`
				Decision   *string `json:"reviewDecision"`
				MergeState string  `json:"mergeStateStatus"`
				BaseRef    *struct {
					Name       string `json:"name"`
					Protection *struct {
						Required bool `json:"requiresApprovingReviews"`
					} `json:"branchProtectionRule"`
				} `json:"baseRef"`
				Threads *struct {
					Nodes []struct {
						Resolved bool `json:"isResolved"`
					} `json:"nodes"`
					Page struct {
						Next   *bool  `json:"hasNextPage"`
						Cursor string `json:"endCursor"`
					} `json:"pageInfo"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	query := `query($owner:String!,$repo:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){headRefOid baseRefOid state reviewDecision mergeStateStatus baseRef{name branchProtectionRule{requiresApprovingReviews}} reviewThreads(first:100,after:$cursor){nodes{isResolved} pageInfo{hasNextPage endCursor}}}}}`
	var cursor any
	var review *CareReview
	baseRef := ""
	for page := 0; page < 10; page++ {
		var result reviewPage
		if err := o.revalidator.graphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number, "cursor": cursor}, &result); err != nil {
			return nil, err
		}
		pr := result.Repository.PR
		if pr == nil || pr.Head != head || pr.Base != base || pr.State != "OPEN" || pr.BaseRef == nil || pr.BaseRef.Name == "" {
			return nil, ErrStaleResource
		}
		if pr.Threads == nil || pr.Threads.Nodes == nil || pr.Threads.Page.Next == nil {
			return nil, ErrIncompleteCareReview
		}
		if review == nil {
			review = &CareReview{HeadSHA: head, BaseSHA: base, Decision: pr.Decision, MergeState: pr.MergeState}
			baseRef = pr.BaseRef.Name
			if pr.BaseRef.Protection != nil {
				review.ApprovalRequired = pr.BaseRef.Protection.Required
			}
		} else if baseRef != pr.BaseRef.Name || review.MergeState != pr.MergeState || (review.Decision == nil) != (pr.Decision == nil) || review.Decision != nil && *review.Decision != *pr.Decision {
			return nil, ErrStaleResource
		}
		for _, thread := range pr.Threads.Nodes {
			if !thread.Resolved {
				review.UnresolvedThreads++
			}
		}
		if !*pr.Threads.Page.Next {
			break
		}
		if page == 9 || pr.Threads.Page.Cursor == "" || pr.Threads.Page.Cursor == cursor {
			return nil, fmt.Errorf("%w: review threads exceed bounded care context", ErrIncompleteCareReview)
		}
		cursor = pr.Threads.Page.Cursor
	}
	// Rulesets supplement classic branch protection. Never infer that a null
	// reviewDecision alone means this branch requires no approval.
	for page := 1; page <= 10; page++ {
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Count     int               `json:"required_approving_review_count"`
				CodeOwner bool              `json:"require_code_owner_review"`
				LastPush  bool              `json:"require_last_push_approval"`
				Reviewers []json.RawMessage `json:"required_reviewers"`
			} `json:"parameters"`
		}
		if err := o.revalidator.getWithQuery(ctx, []string{"repos", owner, repo, "rules", "branches", baseRef}, url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}, &rules); err != nil {
			return nil, err
		}
		for _, rule := range rules {
			if rule.Type == "pull_request" && (rule.Parameters.Count > 0 || rule.Parameters.CodeOwner || rule.Parameters.LastPush || len(rule.Parameters.Reviewers) > 0) {
				review.ApprovalRequired = true
			}
		}
		if len(rules) < 100 {
			return review, nil
		}
	}
	return nil, fmt.Errorf("%w: branch rules exceed bounded care context", ErrIncompleteCareReview)
}

// graphQL sends read-only queries, so transient failures retry like GETs.
func (r *Revalidator) graphQL(ctx context.Context, query string, variables map[string]any, destination any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	return retryTransientRead(ctx, func() error { return r.graphQLOnce(ctx, body, destination) })
}

func (r *Revalidator) graphQLOnce(ctx context.Context, body []byte, destination any) error {
	token, err := r.readToken(ctx)
	if err != nil {
		return err
	}
	endpoint := *r.apiRoot
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/graphql"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/vnd.github+json")
	var response struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := r.performJSON(request, &response); err != nil {
		return err
	}
	if len(response.Errors) > 0 || len(response.Data) == 0 || string(response.Data) == "null" {
		return ErrIncompleteCareReview
	}
	return json.Unmarshal(response.Data, destination)
}
