package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// IssueParentSpec is a wait condition, not a failed implementation attempt: a
// parent spec is implemented through its slices, which are queued on their own.
type IssueParentSpec struct {
	Number   int64
	Children []int64
}

func (e *IssueParentSpec) Error() string {
	numbers := make([]string, 0, 10)
	for index, number := range e.Children {
		if index == 10 {
			numbers = append(numbers, "…")
			break
		}
		numbers = append(numbers, fmt.Sprintf("#%d", number))
	}
	noun := "child issues"
	if len(e.Children) == 1 {
		noun = "child issue"
	}
	return fmt.Sprintf("Skipped: #%d is a parent spec with %d %s (%s); its slices are implemented instead. Remove dirigent:ready from #%d", e.Number, len(e.Children), noun, strings.Join(numbers, ", "), e.Number)
}

// Each timeline and sub-issue page holds 100 entries.
const maximumParentPages = 10

// ParentSpecChildren returns the issues that make the target a parent spec:
// its GitHub sub-issues and same-repository issues whose declared Parent or
// planning links name it. Mentions elsewhere in an issue body do not count.
// A lookup failure is returned rather than read as "not a parent".
func (p *IssueProvider) ParentSpecChildren(ctx context.Context, repository string, number int64, subIssues int) ([]int64, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || repo == "" || strings.ContainsAny(repository, "?#\\") {
		return nil, errors.New("invalid repository")
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + fmt.Sprintf("/issues/%d", number)
	parent := strings.ToLower(fmt.Sprintf("https://github.com/%s/issues/%d", repository, number))
	children := map[int64]bool{}
	if subIssues > 0 {
		for page := 1; ; page++ {
			if page > maximumParentPages {
				return nil, errors.New("sub-issues exceed the observation bound")
			}
			var batch []struct {
				Number int64 `json:"number"`
			}
			if err := p.read(ctx, fmt.Sprintf("%s/sub_issues?per_page=100&page=%d", path, page), &batch); err != nil {
				return nil, err
			}
			for _, issue := range batch {
				if issue.Number > 0 && issue.Number != number {
					children[issue.Number] = true
				}
			}
			if len(batch) < 100 {
				break
			}
		}
	}
	// A Parent declaration names the parent, so GitHub records it as a
	// cross-reference on the parent's timeline; only those sources are parsed.
	for page := 1; ; page++ {
		if page > maximumParentPages {
			return nil, errors.New("issue timeline exceeds the observation bound")
		}
		var events []struct {
			Event  string `json:"event"`
			Source struct {
				Issue *struct {
					Number        int64           `json:"number"`
					Body          string          `json:"body"`
					RepositoryURL string          `json:"repository_url"`
					PR            json.RawMessage `json:"pull_request"`
				} `json:"issue"`
			} `json:"source"`
		}
		if err := p.read(ctx, fmt.Sprintf("%s/timeline?per_page=100&page=%d", path, page), &events); err != nil {
			return nil, err
		}
		for _, event := range events {
			source := event.Source.Issue
			if event.Event != "cross-referenced" || source == nil || len(source.PR) > 0 || source.Number < 1 || source.Number == number || !sameRepository(source.RepositoryURL, repository) {
				continue
			}
			// A malformed declaration does not positively establish a parent.
			links, err := declaredSpecLinks(source.Body, owner, repo, false)
			if err != nil {
				continue
			}
			for _, link := range links {
				if strings.ToLower(link) == parent {
					children[source.Number] = true
				}
			}
		}
		if len(events) < 100 {
			break
		}
	}
	numbers := make([]int64, 0, len(children))
	for child := range children {
		numbers = append(numbers, child)
	}
	sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })
	return numbers, nil
}

func sameRepository(repositoryURL, repository string) bool {
	parsed, err := url.Parse(repositoryURL)
	return err == nil && strings.HasSuffix(strings.ToLower(parsed.Path), "/repos/"+strings.ToLower(repository))
}
