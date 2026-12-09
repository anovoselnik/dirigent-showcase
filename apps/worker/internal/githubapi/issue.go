package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/httpclient"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type IssueSnapshot struct {
	Number                                                   int64
	Title, Body, Baseline, BaseRef, BaseSHA, Branch, HeadSHA string
	BranchExists                                             bool
	PullRequestNumber                                        int64
	PullRequestURL                                           string
	Owned                                                    bool
	EarlierPullRequests                                      []EarlierPullRequest
	SubIssues                                                int
}

// EarlierPullRequest is a closed or merged pull request for the managed branch
// that no longer holds it. It is history, not ownership.
type EarlierPullRequest struct {
	Number int64
	Merged bool
}

// PublicationConflict is an issue-level wait: a human must resolve the named
// branch or pull request before Dirigent can publish for this issue.
type PublicationConflict struct{ Reason string }

func (e *PublicationConflict) Error() string { return e.Reason }

// IssueBlocked is a wait condition, not a failed implementation attempt.
type IssueBlocked struct{ Numbers []int64 }

func (e *IssueBlocked) Error() string {
	numbers := make([]string, 0, 10)
	for index, number := range e.Numbers {
		if index == 10 {
			break
		}
		numbers = append(numbers, fmt.Sprintf("#%d", number))
	}
	return "Waiting for GitHub prerequisite issues " + strings.Join(numbers, ", ")
}

// IssueIneligible is an observed no-work state. It is deliberately distinct
// from stale baselines and provider failures: a closed or unselected issue is
// safe to settle, while an unavailable provider must still be retried.
type IssueIneligible struct{ Reason string }

func (e *IssueIneligible) Error() string { return "issue is no longer eligible: " + e.Reason }

type IssueProvider struct {
	RequireReady bool
	Root         string
	Token        string
	TokenSource  ReadTokenSource
	Client       *http.Client
	Push         func(context.Context, string, string, workerapi.Publication, workerapi.EffectAuthorization) error
	Workspace    string
}

func NewIssueProvider(root, token string) (*IssueProvider, error) {
	parsed, err := url.Parse(root)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1"))) {
		return nil, errors.New("GitHub API must use HTTPS")
	}
	if token == "" {
		return nil, errors.New("read-only GitHub token is required")
	}
	return &IssueProvider{Root: strings.TrimRight(root, "/"), Token: token, Client: httpclient.New(30 * time.Second), Push: PushPublication}, nil
}
func ownedIssueMarker(repository string, number int64) string {
	return fmt.Sprintf("<!-- dirigent-issue:%s:%d -->", repository, number)
}
func (p *IssueProvider) LoadIssue(ctx context.Context, target workerapi.ResourceTarget) (IssueSnapshot, error) {
	return p.readIssue(ctx, target, false)
}

// ObserveIssueTarget binds a supervised claim to current issue/repository facts.
// Eligibility and publication inspection follow durable recovery inside the attempt.
func (p *IssueProvider) ObserveIssueTarget(ctx context.Context, target workerapi.ResourceTarget) (IssueSnapshot, error) {
	return p.readIssue(ctx, target, true)
}

func (p *IssueProvider) readIssue(ctx context.Context, target workerapi.ResourceTarget, targetOnly bool) (IssueSnapshot, error) {
	token := p.Token
	if p.TokenSource != nil {
		var err error
		token, err = p.TokenSource.Token(ctx)
		if err != nil {
			return IssueSnapshot{}, err
		}
	}
	snapshot, err := p.loadSnapshot(ctx, target, token, targetOnly)
	var failure *issueHTTPFailure
	if p.TokenSource == nil || !errors.As(err, &failure) || !failure.AuthorizationRejected() {
		return snapshot, err
	}
	p.TokenSource.Invalidate(token)
	token, err = p.TokenSource.Token(ctx)
	if err != nil {
		return IssueSnapshot{}, err
	}
	return p.loadSnapshot(ctx, target, token, targetOnly)
}
func (p *IssueProvider) VerifyIssueLink(ctx context.Context, target workerapi.ResourceTarget, number int64) error {
	if target.Kind != "issue" || target.Number == nil {
		return errors.New("explicit originating issue required")
	}
	token := p.Token
	if p.TokenSource != nil {
		var err error
		token, err = p.TokenSource.Token(ctx)
		if err != nil {
			return err
		}
	}
	return verifyIssueLink(ctx, p.Root, token, target.Repository, number, *target.Number)
}

func (p *IssueProvider) load(ctx context.Context, target workerapi.ResourceTarget, token string) (IssueSnapshot, error) {
	return p.loadSnapshot(ctx, target, token, false)
}

func (p *IssueProvider) loadSnapshot(ctx context.Context, target workerapi.ResourceTarget, token string, targetOnly bool) (IssueSnapshot, error) {
	var snapshot IssueSnapshot
	if target.Kind != "issue" || target.Number == nil || *target.Number < 1 {
		return snapshot, errors.New("explicit issue target required")
	}
	owner, name, ok := strings.Cut(target.Repository, "/")
	if !ok || owner == "" || name == "" || strings.ContainsAny(target.Repository, "?#\\") {
		return snapshot, errors.New("invalid repository")
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	var issue struct {
		Number int64           `json:"number"`
		Title  string          `json:"title"`
		Body   string          `json:"body"`
		State  string          `json:"state"`
		PR     json.RawMessage `json:"pull_request"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		SubIssues struct {
			Total int `json:"total"`
		} `json:"sub_issues_summary"`
	}
	if _, err := p.request(ctx, "GET", fmt.Sprintf("%s/issues/%d", path, *target.Number), token, nil, &issue); err != nil {
		return snapshot, err
	}
	if issue.Number != *target.Number || len(issue.PR) > 0 {
		return snapshot, errors.New("target is not an issue")
	}
	if !targetOnly && issue.State != "open" {
		return snapshot, &IssueIneligible{Reason: "closed"}
	}
	if !targetOnly && p.RequireReady {
		ready := false
		for _, label := range issue.Labels {
			ready = ready || label.Name == "dirigent:ready"
		}
		if !ready {
			return snapshot, &IssueIneligible{Reason: "dirigent:ready label removed"}
		}
	}
	if len(issue.Body) > 100<<10 || len(issue.Title) > 1000 {
		return snapshot, errors.New("issue specification exceeds the local reasoning bound")
	}
	snapshot = IssueSnapshot{Number: issue.Number, Title: issue.Title, Body: issue.Body, Baseline: issueBaseline(issue.Number, issue.Title, issue.Body), Branch: fmt.Sprintf("dirigent/issue-%d", issue.Number), SubIssues: issue.SubIssues.Total}
	var repository struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := p.request(ctx, "GET", path, token, nil, &repository); err != nil {
		return snapshot, err
	}
	if repository.DefaultBranch == "" || (target.DefaultBranch != "" && repository.DefaultBranch != target.DefaultBranch) {
		return snapshot, ErrStaleResource
	}
	snapshot.BaseRef = repository.DefaultBranch
	var commit struct {
		SHA string `json:"sha"`
	}
	if _, err := p.request(ctx, "GET", path+"/commits/"+url.PathEscape(snapshot.BaseRef), token, nil, &commit); err != nil {
		return snapshot, err
	}
	if !fullSHA(commit.SHA) {
		return snapshot, errors.New("invalid default branch head")
	}
	snapshot.BaseSHA = commit.SHA
	snapshot.HeadSHA = commit.SHA
	if targetOnly {
		return snapshot, nil
	}
	head, exists, err := p.branchHead(ctx, path, snapshot.Branch, token)
	if err != nil {
		return snapshot, err
	}
	if exists {
		snapshot.BranchExists = true
		snapshot.HeadSHA = head
	}
	var pulls []branchPullRequest
	query := url.Values{"head": {owner + ":" + snapshot.Branch}, "state": {"all"}, "per_page": {"100"}}
	if _, err := p.request(ctx, "GET", path+"/pulls?"+query.Encode(), token, nil, &pulls); err != nil {
		return snapshot, err
	}
	var open []branchPullRequest
	for _, pr := range pulls {
		if pr.Number < 1 {
			return snapshot, errors.New("GitHub returned an invalid pull request")
		}
		if pr.State == "open" {
			open = append(open, pr)
		} else if strings.EqualFold(pr.Head.Repo.FullName, target.Repository) {
			snapshot.EarlierPullRequests = append(snapshot.EarlierPullRequests, EarlierPullRequest{Number: pr.Number, Merged: pr.MergedAt != nil})
		}
	}
	sort.Slice(snapshot.EarlierPullRequests, func(i, j int) bool {
		return snapshot.EarlierPullRequests[i].Number < snapshot.EarlierPullRequests[j].Number
	})
	if len(open) > 1 {
		numbers := make([]string, len(open))
		for i, pr := range open {
			numbers[i] = fmt.Sprintf("#%d", pr.Number)
		}
		return snapshot, &PublicationConflict{Reason: fmt.Sprintf("Branch %s has several open pull requests (%s); close all but one", snapshot.Branch, strings.Join(numbers, ", "))}
	}
	if len(open) == 1 {
		pr := open[0]
		switch {
		case pr.Head.Ref != snapshot.Branch || !strings.EqualFold(pr.Head.Repo.FullName, target.Repository):
			return snapshot, &PublicationConflict{Reason: fmt.Sprintf("Open pull request #%d publishes %s from another repository; close it so Dirigent can publish from %s", pr.Number, snapshot.Branch, target.Repository)}
		case pr.Base.Ref != snapshot.BaseRef:
			return snapshot, &PublicationConflict{Reason: fmt.Sprintf("Open pull request #%d for %s targets %s instead of %s; retarget or close it", pr.Number, snapshot.Branch, pr.Base.Ref, snapshot.BaseRef)}
		case pr.Head.SHA != snapshot.HeadSHA:
			return snapshot, &PublicationConflict{Reason: fmt.Sprintf("Open pull request #%d does not match the current head of %s; close it or restore the branch it was opened from", pr.Number, snapshot.Branch)}
		}
		snapshot.PullRequestNumber = pr.Number
		snapshot.PullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", target.Repository, pr.Number)
		snapshot.Owned = strings.Contains(pr.Body, ownedIssueMarker(target.Repository, *target.Number))
		return snapshot, nil
	}
	// A closed pull request is history once its branch is gone or recreated.
	// A branch still at its last head may hold someone's work.
	for _, pr := range pulls {
		if snapshot.BranchExists && pr.Head.SHA == snapshot.HeadSHA {
			return snapshot, &PublicationConflict{Reason: pr.heldBranchReason(snapshot.Branch)}
		}
	}
	return snapshot, nil
}

// branchHead reports a managed branch's current head, or its absence.
func (p *IssueProvider) branchHead(ctx context.Context, path, branch, token string) (string, bool, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	status, err := p.request(ctx, "GET", path+"/git/ref/heads/"+url.PathEscape(branch), token, nil, &ref)
	if status == 404 {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !fullSHA(ref.Object.SHA) {
		return "", false, errors.New("invalid publication branch head")
	}
	return ref.Object.SHA, true, nil
}

type branchPullRequest struct {
	Number   int64   `json:"number"`
	Body     string  `json:"body"`
	State    string  `json:"state"`
	MergedAt *string `json:"merged_at"`
	Head     struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (pr branchPullRequest) heldBranchReason(branch string) string {
	if pr.MergedAt != nil {
		return fmt.Sprintf("Branch %s still points at merged pull request #%d; delete the branch to implement the issue again", branch, pr.Number)
	}
	return fmt.Sprintf("Branch %s still points at closed pull request #%d; reopen #%d or delete the branch to implement the issue again", branch, pr.Number, pr.Number)
}

func (p *IssueProvider) Recheck(ctx context.Context, target workerapi.ResourceTarget, publication workerapi.Publication, auth workerapi.EffectAuthorization) error {
	snapshot, err := p.load(ctx, target, auth.Token)
	if err != nil {
		return err
	}
	if snapshot.Baseline != target.ObservedBaseline || snapshot.BaseSHA != publication.BaseSHA || snapshot.BaseRef != publication.BaseRef || snapshot.Branch != publication.Branch {
		return ErrStaleResource
	}
	if snapshot.PullRequestNumber > 0 && !snapshot.Owned {
		return errors.New("pull request is not controller owned")
	}
	if snapshot.BranchExists {
		if snapshot.HeadSHA != publication.ExpectedHead && snapshot.HeadSHA != publication.HeadSHA {
			return ErrStaleResource
		}
	} else if publication.ExpectedHead != "" {
		return ErrStaleResource
	}
	return nil
}
func (p *IssueProvider) Publish(ctx context.Context, target workerapi.ResourceTarget, publication workerapi.Publication, marker string, auth workerapi.EffectAuthorization) (string, error) {
	if auth.Permission != "publication:write" || auth.Repository != target.Repository || !auth.ExpiresAt.After(time.Now()) {
		return "", errors.New("publication authority is not current")
	}
	if err := p.Recheck(ctx, target, publication, auth); err != nil {
		return "", err
	}
	if auth.Check == nil {
		return "", errors.New("live Rails publication check is required")
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if p.Push == nil {
		return "", errors.New("publication push executor is missing")
	}
	beforePush, err := p.load(ctx, target, auth.Token)
	if err != nil {
		return "", err
	}
	if !beforePush.BranchExists || beforePush.HeadSHA != publication.HeadSHA {
		if err := p.Push(ctx, p.Workspace, target.Repository, publication, auth); err != nil {
			return "", err
		}
	}
	// The durable Publication identifies a lost response. A replacement attempt
	// settles an unchanged orphan branch before implementing again from scratch.
	snapshot, err := p.load(ctx, target, auth.Token)
	if err != nil {
		return "", err
	}
	if snapshot.HeadSHA != publication.HeadSHA || snapshot.BaseSHA != publication.BaseSHA || snapshot.Baseline != target.ObservedBaseline {
		return "", ErrStaleResource
	}
	body := publicationBody(target, publication, marker, snapshot.EarlierPullRequests)
	payload := map[string]any{"title": NeutralizeClosingReferences(publication.Title), "body": body}
	method := "PATCH"
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d", target.Repository, snapshot.PullRequestNumber)
	if snapshot.PullRequestNumber == 0 {
		method = "POST"
		endpoint = "/repos/" + target.Repository + "/pulls"
		payload["head"] = publication.Branch
		payload["base"] = publication.BaseRef
		payload["draft"] = publication.Draft
	} else if !snapshot.Owned {
		return "", errors.New("existing pull request is not controller owned")
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	var pr struct {
		Number int64 `json:"number"`
	}
	if _, err := p.request(ctx, method, endpoint, auth.Token, payload, &pr); err != nil {
		return "", err
	}
	if pr.Number < 1 {
		return "", errors.New("GitHub publication result is ambiguous")
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	// Labeling belongs to publication: recovery must not mark an unwatched PR
	// complete after a crash between PR creation and enrollment in care.
	if err := p.ensureWatchLabel(ctx, target.Repository, auth); err != nil {
		return "", err
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	var labels []struct {
		Name string `json:"name"`
	}
	if _, err := p.request(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/labels", target.Repository, pr.Number), auth.Token, map[string]any{"labels": []string{"dirigent:watch"}}, &labels); err != nil {
		return "", err
	}
	watched := false
	for _, label := range labels {
		watched = watched || label.Name == "dirigent:watch"
	}
	if !watched {
		return "", errors.New("publication watch label was not applied")
	}
	if err := verifyIssueLink(ctx, p.Root, auth.Token, target.Repository, pr.Number, *target.Number); err != nil {
		return "", err
	}
	return fmt.Sprintf("github-pr:%d", pr.Number), nil
}
func (p *IssueProvider) ensureWatchLabel(ctx context.Context, repository string, auth workerapi.EffectAuthorization) error {
	path := "/repos/" + repository + "/labels"
	var label json.RawMessage
	status, err := p.request(ctx, "GET", path+"/dirigent:watch", auth.Token, nil, &label)
	if err == nil || status != http.StatusNotFound {
		return err
	}
	if err := auth.Check(ctx); err != nil {
		return err
	}
	status, err = p.request(ctx, "POST", path, auth.Token, map[string]string{"name": "dirigent:watch", "color": "7057ff", "description": "Dirigent monitors this PR and may repair its same-repository branch"}, &label)
	if status == http.StatusUnprocessableEntity {
		// Another publication may have created the repository label concurrently.
		_, err = p.request(ctx, "GET", path+"/dirigent:watch", auth.Token, nil, &label)
	}
	return err
}
func (p *IssueProvider) request(ctx context.Context, method, path, token string, payload, result any) (int, error) {
	if method != http.MethodGet {
		return p.requestOnce(ctx, method, path, token, payload, result)
	}
	var status int
	err := retryTransientRead(ctx, func() (err error) {
		status, err = p.requestOnce(ctx, method, path, token, payload, result)
		return err
	})
	return status, err
}

func (p *IssueProvider) requestOnce(ctx context.Context, method, path, token string, payload, result any) (int, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, p.Root+path, body)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := p.Client.Do(request)
	if err != nil {
		return 0, errors.New("GitHub request failed")
	}
	defer response.Body.Close()
	root, _ := url.Parse(p.Root)
	if err := responseRateLimit(root, response); err != nil {
		return response.StatusCode, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response.StatusCode, &issueHTTPFailure{newHTTPFailure(root, response)}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumGitHubResponseBytes+1))
	if err != nil {
		return response.StatusCode, err
	}
	if len(data) > maximumGitHubResponseBytes {
		return response.StatusCode, errors.New("GitHub response exceeds bound")
	}
	return response.StatusCode, json.Unmarshal(data, result)
}

// issueHTTPFailure lets issue publication refresh a rejected authorization.
type issueHTTPFailure struct{ failure *HTTPFailure }

func (failure *issueHTTPFailure) Temporary() bool { return failure.failure.Transient }
func (failure *issueHTTPFailure) Error() string   { return failure.failure.Error() }
func (failure *issueHTTPFailure) Unwrap() error   { return failure.failure }
func (failure *issueHTTPFailure) AuthorizationRejected() bool {
	return failure.failure.Status == 401 || failure.failure.Status == 403
}
func fullSHA(value string) bool {
	return len(value) == 40 && strings.Trim(value, "0123456789abcdef") == ""
}

func (p *IssueProvider) Executor(workspace string) workerapi.PublicationExecutor {
	copy := *p
	copy.Workspace = workspace
	return &copy
}

func publicationBody(target workerapi.ResourceTarget, publication workerapi.Publication, marker string, earlier []EarlierPullRequest) string {
	body := issueImplementationBody(publication.Body, target.Repository, *target.Number)
	if len(earlier) > 0 {
		references := make([]string, len(earlier))
		for i, pr := range earlier {
			state := "closed"
			if pr.Merged {
				state = "merged"
			}
			references[i] = fmt.Sprintf("#%d (%s)", pr.Number, state)
		}
		body += "\n\nEarlier pull requests for this issue: " + strings.Join(references, ", ") + "."
	}
	return body + "\n\n" + ownedIssueMarker(target.Repository, *target.Number) + "\n" + marker
}
