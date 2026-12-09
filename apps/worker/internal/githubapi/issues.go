package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type IssueCandidate struct {
	RepositoryURL string          `json:"repository_url"`
	Number        int64           `json:"number"`
	Title         string          `json:"title"`
	Body          string          `json:"body"`
	State         string          `json:"state"`
	StateReason   string          `json:"state_reason"`
	PR            json.RawMessage `json:"pull_request"`
	Labels        []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (p *IssueProvider) read(ctx context.Context, path string, result any) error {
	token := p.Token
	var err error
	if p.TokenSource != nil {
		token, err = p.TokenSource.Token(ctx)
		if err != nil {
			return err
		}
	}
	_, err = p.request(ctx, "GET", path, token, nil, result)
	var rejected *issueHTTPFailure
	if p.TokenSource != nil && errors.As(err, &rejected) && rejected.AuthorizationRejected() {
		p.TokenSource.Invalidate(token)
		token, err = p.TokenSource.Token(ctx)
		if err != nil {
			return err
		}
		_, err = p.request(ctx, "GET", path, token, nil, result)
	}
	return err
}

// Observe one bounded inventory, ordered by explicit priority then issue number.
// An incomplete inventory is actionable rather than silently starving its tail.
func (p *IssueProvider) DiscoverIssues(ctx context.Context, repository string) ([]IssueCandidate, error) {
	var candidates []IssueCandidate
	for page := 1; page <= 10; page++ {
		var batch []IssueCandidate
		if err := p.read(ctx, fmt.Sprintf("/repos/%s/issues?state=open&labels=dirigent%%3Aready&sort=created&direction=asc&per_page=100&page=%d", repository, page), &batch); err != nil {
			return nil, err
		}
		for _, issue := range batch {
			if len(issue.PR) == 0 {
				candidates = append(candidates, issue)
			}
		}
		if len(batch) < 100 {
			sort.SliceStable(candidates, func(i, j int) bool {
				a, b := issuePriority(candidates[i]), issuePriority(candidates[j])
				if a != b {
					return a < b
				}
				return candidates[i].Number < candidates[j].Number
			})
			return candidates, nil
		}
	}
	return nil, errors.New("issue inventory exceeds 1000 entries; narrow the ready queue")
}

func (p *IssueProvider) IssueCandidate(ctx context.Context, repository string, number int64) (IssueCandidate, error) {
	var issue IssueCandidate
	err := p.read(ctx, fmt.Sprintf("/repos/%s/issues/%d", repository, number), &issue)
	return issue, err
}
func (issue IssueCandidate) Ready() bool {
	if issue.State != "open" || len(issue.PR) > 0 {
		return false
	}
	for _, label := range issue.Labels {
		if label.Name == "dirigent:ready" {
			return true
		}
	}
	return false
}
func (issue IssueCandidate) Priority() int { return issuePriority(issue) }
func issuePriority(issue IssueCandidate) int {
	priority := 100
	for _, label := range issue.Labels {
		for _, prefix := range []string{"priority:", "priority/", "p"} {
			if strings.HasPrefix(strings.ToLower(label.Name), prefix) {
				if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.ToLower(label.Name), prefix))); err == nil && n >= 0 && n < priority {
					priority = n
				}
			}
		}
	}
	return priority
}

func (p *IssueProvider) IssuePrerequisite(ctx context.Context, repository string, number int64, publications []workerv1.WorkerTaskState, defaultBranch string) error {
	var issue IssueCandidate
	if err := p.read(ctx, fmt.Sprintf("/repos/%s/issues/%d", repository, number), &issue); err != nil {
		return err
	}
	if issue.State != "closed" || issue.StateReason != "completed" {
		return &IssueBlocked{Numbers: []int64{number}}
	}
	for _, task := range publications {
		if task.Number != number || task.Publication == nil || task.Publication.State == "not_published" {
			continue
		}
		publication := task.Publication
		if publication.PullRequestNumber == nil {
			return &IssueBlocked{Numbers: []int64{number}}
		}
		var pr struct {
			Merged bool `json:"merged"`
			Base   struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if err := p.read(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repository, *publication.PullRequestNumber), &pr); err != nil {
			return err
		}
		if !pr.Merged || pr.Base.Ref != defaultBranch {
			return &IssueBlocked{Numbers: []int64{number}}
		}
	}
	return nil
}

// Completion is observed, never implemented by closing an issue. A merge into
// another target or an issue closed as not planned remains an actionable wait.
func (p *IssueProvider) IssueCompletion(ctx context.Context, repository, defaultBranch string, task workerv1.WorkerTaskState) (string, string, error) {
	if task.Publication == nil || task.Publication.PullRequestNumber == nil {
		return "awaiting_merge", "Publication has no confirmed pull request", nil
	}
	var pr struct {
		Merged bool   `json:"merged"`
		State  string `json:"state"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := p.read(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repository, *task.Publication.PullRequestNumber), &pr); err != nil {
		return "", "", err
	}
	if !pr.Merged {
		if pr.State == "closed" {
			return "closed_unmerged", "Published PR closed without merging", nil
		}
		return "awaiting_merge", "Waiting for human merge", nil
	}
	if pr.Base.Ref != defaultBranch {
		return "recovery_required", "PR merged into another target; deliver the issue to the default branch", nil
	}
	var issue IssueCandidate
	if err := p.read(ctx, fmt.Sprintf("/repos/%s/issues/%d", repository, task.Number), &issue); err != nil {
		return "", "", err
	}
	if issue.State != "closed" || issue.StateReason != "completed" {
		return "recovery_required", "PR merged but its originating issue is not closed as completed; verify the work and close it as completed", nil
	}
	return "completed", "Originating issue completed after merge to the default branch", nil
}

var prerequisiteLine = regexp.MustCompile(`(?i)^Depends on:\s*(issue|pull_request):([1-9][0-9]*)(?:\s+(succeeded|ready|merged))?\s*$`)

func (p *IssueProvider) CheckPrerequisites(ctx context.Context, target workerapi.ResourceTarget, body string, control *workerv1.TaskControl) error {
	_, err := p.CheckIssuePrerequisites(ctx, target, body, control)
	return err
}

// CheckIssuePrerequisites also returns issue numbers listed under a markdown
// "Blocked by" section that no honoured prerequisite covers. Those lists are
// not prerequisites; callers surface them so the gap is visible.
func (p *IssueProvider) CheckIssuePrerequisites(ctx context.Context, target workerapi.ResourceTarget, body string, control *workerv1.TaskControl) ([]int64, error) {
	honoured, err := p.checkPrerequisites(ctx, target, body, control)
	if err != nil || target.Kind != "issue" {
		return nil, err
	}
	var unsupported []int64
	for _, number := range BlockedByReferences(body) {
		if !honoured[number] && number != *target.Number {
			unsupported = append(unsupported, number)
		}
	}
	return unsupported, nil
}

func (p *IssueProvider) checkPrerequisites(ctx context.Context, target workerapi.ResourceTarget, body string, control *workerv1.TaskControl) (map[int64]bool, error) {
	honoured := map[int64]bool{}
	links := append([]workerv1.IssueDependency{}, control.Dependencies...)
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "depends on:") {
			continue
		}
		match := prerequisiteLine.FindStringSubmatch(line)
		if match == nil {
			return nil, errors.New("invalid Depends on declaration; use issue:12 succeeded or pull_request:12 merged")
		}
		number, _ := strconv.ParseInt(match[2], 10, 64)
		kind, policy := strings.ToLower(match[1]), strings.ToLower(match[3])
		if policy == "" {
			policy = "ready"
			if kind == "issue" {
				policy = "succeeded"
			}
		}
		links = append(links, workerv1.IssueDependency{Prerequisite: workerv1.ControlResource{Kind: workerv1.ControlResourceKind(kind), Number: &number}, Dependent: workerv1.ControlResource{Kind: workerv1.ControlResourceKind(target.Kind), Number: target.Number}, Policy: workerv1.IssueDependencyPolicy(policy)})
		if len(links) > 120 {
			return nil, errors.New("issue prerequisites exceed the observation bound")
		}
	}
	for _, link := range links {
		if string(link.Dependent.Kind) != target.Kind || link.Dependent.Number == nil || *link.Dependent.Number != *target.Number {
			continue
		}
		if link.Prerequisite.Number == nil {
			return nil, errors.New("prerequisite number is missing")
		}
		number := *link.Prerequisite.Number
		honoured[number] = true
		if link.Prerequisite.Kind == "issue" {
			if target.Kind == "issue" && number == *target.Number {
				return nil, errors.New("issue cannot depend on itself")
			}
			if err := p.IssuePrerequisite(ctx, target.Repository, number, control.Tasks, control.DefaultBranch); err != nil {
				return nil, err
			}
		} else {
			var pr struct {
				Merged     bool   `json:"merged"`
				State      string `json:"state"`
				Draft      bool   `json:"draft"`
				Mergeable  *bool  `json:"mergeable"`
				MergeState string `json:"mergeable_state"`
				Head       struct {
					SHA string `json:"sha"`
				} `json:"head"`
			}
			if err := p.read(ctx, fmt.Sprintf("/repos/%s/pulls/%d", target.Repository, number), &pr); err != nil {
				return nil, err
			}
			satisfied := pr.Merged
			if !satisfied && link.Policy != "merged" && pr.State == "open" {
				for _, report := range control.Tasks {
					if report.Number == number && report.ResourceKind == "pull_request" && report.ObservedHead != nil && *report.ObservedHead == pr.Head.SHA && report.Outcome != nil && report.Outcome.Care != nil && (report.Status == "completed" || report.Status == "deferred") && (report.Outcome.Handoff == nil || report.Outcome.Handoff.UnresolvedAction == nil || *report.Outcome.Handoff.UnresolvedAction == "") {
						satisfied = (report.Outcome.Care.Outcome == "ready" || report.Outcome.Care.Outcome == "observed")
						if link.Policy == "ready" {
							satisfied = report.Outcome.Care.Outcome == "ready" && !pr.Draft && pr.Mergeable != nil && *pr.Mergeable && pr.MergeState == "clean"
						}
					}
				}
			}
			if !satisfied {
				return nil, &IssueBlocked{Numbers: []int64{number}}
			}
		}
	}
	if target.Kind != "issue" {
		return honoured, nil
	}
	for page := 1; page <= 3; page++ {
		var dependencies []IssueCandidate
		if err := p.read(ctx, fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by?per_page=100&page=%d", target.Repository, *target.Number, page), &dependencies); err != nil {
			return nil, err
		}
		for _, dependency := range dependencies {
			repository := target.Repository
			publications := control.Tasks
			if dependency.RepositoryURL != "" {
				parsed, err := url.Parse(dependency.RepositoryURL)
				if err != nil {
					return nil, errors.New("native prerequisite has invalid repository identity")
				}
				parts := strings.Split(strings.TrimPrefix(parsed.Path, "/repos/"), "/")
				if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" || !strings.HasPrefix(parsed.Path, "/repos/") || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
					return nil, errors.New("native prerequisite has invalid repository identity")
				}
				repository = strings.Join(parts, "/")
				if !strings.EqualFold(repository, target.Repository) {
					publications = nil
				}
			}
			if strings.EqualFold(repository, target.Repository) {
				honoured[dependency.Number] = true
			}
			if err := p.IssuePrerequisite(ctx, repository, dependency.Number, publications, control.DefaultBranch); err != nil {
				return nil, err
			}
		}
		if len(dependencies) < 100 {
			return honoured, nil
		}
	}
	return nil, errors.New("native prerequisites exceed the observation bound")
}
