package githubapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// NeutralizeClosingReferences keeps agent prose and commands intact while making
// references non-closing. Only the controller may add a closing relationship.
var closingReference = regexp.MustCompile(`(?i)\b(close[sd]?|fix(?:es|ed)?|resolve[sd]?)\b([\t :*_~]*)(#[0-9]+|[a-z0-9_.-]+/[a-z0-9_.-]+#[0-9]+|<?https?://github\.com/|\[)`)

func NeutralizeClosingReferences(text string) string {
	return closingReference.ReplaceAllString(text, "Refs${2}${3}")
}

func issueImplementationBody(body, repository string, number int64) string {
	return fmt.Sprintf("Closes %s#%d\n\n%s", repository, number, NeutralizeClosingReferences(body))
}

// Require the exact relationship, including repository identity. A truncated or
// partial GraphQL result is not evidence that unrelated issues will stay open.
func verifyIssueLink(ctx context.Context, root, token, repository string, prNumber, issueNumber int64) error {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || prNumber < 1 || issueNumber < 1 {
		return errors.New("invalid publication issue identity")
	}
	var result struct {
		Repository *struct {
			DefaultBranch *struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
			PullRequest *struct {
				Number  int64  `json:"number"`
				BaseRef string `json:"baseRefName"`
				Body    string `json:"body"`
				Issues  struct {
					Nodes []struct {
						Number     int64 `json:"number"`
						Repository struct {
							Name string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"nodes"`
					PageInfo struct {
						HasNextPage bool `json:"hasNextPage"`
					} `json:"pageInfo"`
				} `json:"closingIssuesReferences"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	p := &MaintenanceProvider{Root: root}
	err := p.graphQL(ctx, token, `query($owner:String!,$repo:String!,$number:Int!){repository(owner:$owner,name:$repo){defaultBranchRef{name} pullRequest(number:$number){number baseRefName body closingIssuesReferences(first:100){nodes{number repository{nameWithOwner}} pageInfo{hasNextPage}}}}}`, map[string]any{"owner": owner, "repo": repo, "number": prNumber}, &result)
	if err != nil {
		return err
	}
	if result.Repository == nil || result.Repository.PullRequest == nil || result.Repository.DefaultBranch == nil {
		return errors.New("GitHub publication relationship is unavailable")
	}
	pr := result.Repository.PullRequest
	if pr.Number != prNumber || pr.BaseRef != result.Repository.DefaultBranch.Name {
		return errors.New("issue implementation PR must target the repository default branch")
	}
	if pr.Issues.PageInfo.HasNextPage || len(pr.Issues.Nodes) != 1 || pr.Issues.Nodes[0].Number != issueNumber || !strings.EqualFold(pr.Issues.Nodes[0].Repository.Name, repository) || !strings.Contains(pr.Body, fmt.Sprintf("Closes %s#%d", repository, issueNumber)) {
		return errors.New("GitHub has not confirmed the originating issue as the sole closing reference; restore the controller closing line and inspect unrelated links")
	}
	return nil
}
