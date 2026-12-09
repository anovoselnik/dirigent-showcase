package githubapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

const TokenEnvironmentVariable = "DIRIGENT_GITHUB_TOKEN"

const pageSize = 100

type Observer struct {
	revalidator *Revalidator
	now         func() time.Time
}

type PullRequestObservation struct {
	BaseCurrent    bool
	CareReview     *CareReview `json:",omitempty"`
	Author         string
	Labels         []string
	Body           string
	HeadRef        string
	HeadRepository string
	Number         int64
	Title          string
	URL            string
	HeadSHA        string
	BaseSHA        string
	BaseRef        string
	Draft          bool
	Fork           bool
	Mergeable      *bool
	MergeState     string
	CheckDetails   []CheckDetail
	Checks         CheckSummary
	Reviews        ReviewSummary
	StartedAt      time.Time
	CompletedAt    time.Time
}

type CheckSummary struct {
	Total      int
	Successful int
	Failed     int
	Pending    int
	Skipped    int
}

type ReviewSummary struct {
	Total            int
	Approved         int
	ChangesRequested int
	Commented        int
	Dismissed        int
}

type pullRequestObservationResponse struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	NodeID         string    `json:"node_id"`
	Body           string    `json:"body"`
	Number         int64     `json:"number"`
	Title          string    `json:"title"`
	HTMLURL        string    `json:"html_url"`
	State          string    `json:"state"`
	CreatedAt      time.Time `json:"created_at"`
	Draft          bool      `json:"draft"`
	Mergeable      *bool     `json:"mergeable"`
	MergeableState string    `json:"mergeable_state"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

type CheckDetail struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	HeadSHA    string  `json:"head_sha"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	URL        string  `json:"html_url"`
	DetailsURL string  `json:"details_url"`
}
type checkRunsResponse struct {
	CheckRuns []CheckDetail `json:"check_runs"`
}

type reviewResponse struct {
	State string `json:"state"`
}

func NewObserver(apiRoot, token string) (*Observer, error) {
	revalidator, err := NewRevalidator(apiRoot, token)
	if err != nil {
		return nil, err
	}
	return &Observer{revalidator: revalidator, now: time.Now}, nil
}

func NewObserverWithTokenSource(apiRoot string, source ReadTokenSource) (*Observer, error) {
	revalidator, err := NewRevalidatorWithTokenSource(apiRoot, source)
	if err != nil {
		return nil, err
	}
	return &Observer{revalidator: revalidator, now: time.Now}, nil
}

func (observer *Observer) ReadToken(ctx context.Context) (string, error) {
	return observer.revalidator.readToken(ctx)
}

func (observer *Observer) Revalidate(ctx context.Context, target workerapi.ResourceTarget) error {
	return observer.revalidator.Revalidate(ctx, target)
}

func (observer *Observer) Observe(ctx context.Context, target workerapi.ResourceTarget) (PullRequestObservation, error) {
	return observer.observe(ctx, target)
}

// ObserveCurrent starts a care pass from the current published head; the
// controller rechecks action-specific facts before every write.
func (observer *Observer) ObserveCurrent(ctx context.Context, target workerapi.ResourceTarget) (PullRequestObservation, error) {
	owner, repo, number, err := pullRequestTarget(target)
	if err != nil {
		return PullRequestObservation{}, err
	}
	var pr pullRequestObservationResponse
	if err := observer.revalidator.get(ctx, []string{"repos", owner, repo, "pulls", strconv.FormatInt(number, 10)}, &pr); err != nil {
		return PullRequestObservation{}, err
	}
	baseline, err := normalizedBaseline(target.Kind, resourceResponse{Number: pr.Number, State: pr.State, Head: struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}{Ref: pr.Head.Ref, SHA: pr.Head.SHA}})
	if err != nil {
		return PullRequestObservation{}, err
	}
	target.ObservedBaseline = baseline
	return observer.Observe(ctx, target)
}
func (observer *Observer) observe(ctx context.Context, target workerapi.ResourceTarget) (PullRequestObservation, error) {
	startedAt := observer.now().UTC()
	owner, name, number, err := pullRequestTarget(target)
	if err != nil {
		return PullRequestObservation{}, err
	}

	var pullRequest pullRequestObservationResponse
	if err := observer.revalidator.get(ctx, []string{
		"repos", owner, name, "pulls", strconv.FormatInt(number, 10),
	}, &pullRequest); err != nil {
		return PullRequestObservation{}, err
	}
	if pullRequest.Number != number || !watchedPRMatches(target, pullRequest) {
		return PullRequestObservation{}, ErrStaleResource
	}
	currentBaseline, err := normalizedBaseline(target.Kind, resourceResponse{
		Number: pullRequest.Number,
		State:  pullRequest.State,
		Head: struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		}{Ref: pullRequest.Head.Ref, SHA: pullRequest.Head.SHA},
	})
	if err != nil {
		return PullRequestObservation{}, err
	}
	if currentBaseline != target.ObservedBaseline {
		return PullRequestObservation{}, ErrStaleResource
	}
	baseCurrent := false
	if target.BaseRef != "" {
		current, err := observer.revalidator.currentBase(ctx, target.Repository, pullRequest.Base.Ref)
		if err != nil {
			return PullRequestObservation{}, err
		}
		pullRequest.Base.SHA = current
		var comparison struct {
			Behind int `json:"behind_by"`
		}
		if err := observer.revalidator.get(ctx, []string{"repos", owner, name, "compare", current + "..." + pullRequest.Head.SHA}, &comparison); err != nil {
			return PullRequestObservation{}, err
		}
		baseCurrent = comparison.Behind == 0
		if comparison.Behind > 0 && pullRequest.MergeableState != "dirty" {
			pullRequest.MergeableState = "behind"
		}

		if target.BaseRef != "" && (target.BaseRef != pullRequest.Base.Ref || target.BaseSHA != current) {
			return PullRequestObservation{}, ErrStaleResource
		}
	}
	if !validSHA(pullRequest.Base.SHA) {
		return PullRequestObservation{}, errors.New("GitHub pull request base SHA is invalid")
	}
	if pullRequest.Base.Ref == "" {
		return PullRequestObservation{}, errors.New("GitHub pull request base ref is empty")
	}

	checks, details, err := observer.observeChecks(ctx, owner, name, pullRequest.Head.SHA)
	if err != nil {
		return PullRequestObservation{}, err
	}
	reviews, err := observer.observeReviews(ctx, owner, name, number)
	if err != nil {
		return PullRequestObservation{}, err
	}
	completedAt := observer.now().UTC()
	labels := make([]string, 0, len(pullRequest.Labels))
	for _, label := range pullRequest.Labels {
		labels = append(labels, label.Name)
	}
	return PullRequestObservation{
		BaseCurrent: baseCurrent, Author: pullRequest.User.Login, Labels: labels, Number: number,
		Body:           pullRequest.Body,
		HeadRef:        pullRequest.Head.Ref,
		HeadRepository: pullRequest.Head.Repo.FullName,
		Title:          pullRequest.Title,
		URL:            pullRequest.HTMLURL,
		HeadSHA:        strings.ToLower(pullRequest.Head.SHA),
		BaseSHA:        strings.ToLower(pullRequest.Base.SHA),
		BaseRef:        pullRequest.Base.Ref,
		Draft:          pullRequest.Draft,
		Fork:           !strings.EqualFold(pullRequest.Head.Repo.FullName, pullRequest.Base.Repo.FullName),
		Mergeable:      pullRequest.Mergeable,
		MergeState:     normalizedMergeState(pullRequest.MergeableState),
		Checks:         checks,
		CheckDetails:   details,
		Reviews:        reviews,
		StartedAt:      startedAt,
		CompletedAt:    completedAt,
	}, nil
}

func (observer *Observer) observeChecks(ctx context.Context, owner, name, headSHA string) (CheckSummary, []CheckDetail, error) {
	var summary CheckSummary
	details := []CheckDetail{}
	for page := 1; page <= 100; page++ {
		var payload checkRunsResponse
		if err := observer.revalidator.getWithQuery(ctx,
			[]string{"repos", owner, name, "commits", headSHA, "check-runs"},
			url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}},
			&payload,
		); err != nil {
			return CheckSummary{}, nil, err
		}
		for _, check := range payload.CheckRuns {
			if check.HeadSHA != "" && check.HeadSHA != headSHA {
				return CheckSummary{}, nil, ErrStaleResource
			}
			if len(details) < 100 && check.ID > 0 && len(check.Name) <= 200 && len(check.URL) <= 300 && len(check.DetailsURL) <= 300 {
				details = append(details, check)
			}
			summary.Total++
			summarizeCheck(&summary, check.Status, check.Conclusion)
		}
		if len(payload.CheckRuns) < pageSize {
			return summary, details, nil
		}
	}
	return CheckSummary{}, nil, errors.New("GitHub pull request has more than 10000 check runs")
}

func (observer *Observer) observeReviews(ctx context.Context, owner, name string, number int64) (ReviewSummary, error) {
	var summary ReviewSummary
	for page := 1; page <= 100; page++ {
		var payload []reviewResponse
		if err := observer.revalidator.getWithQuery(ctx,
			[]string{"repos", owner, name, "pulls", strconv.FormatInt(number, 10), "reviews"},
			url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}},
			&payload,
		); err != nil {
			return ReviewSummary{}, err
		}
		for _, review := range payload {
			summary.Total++
			switch strings.ToUpper(review.State) {
			case "APPROVED":
				summary.Approved++
			case "CHANGES_REQUESTED":
				summary.ChangesRequested++
			case "COMMENTED", "PENDING":
				summary.Commented++
			case "DISMISSED":
				summary.Dismissed++
			}
		}
		if len(payload) < pageSize {
			return summary, nil
		}
	}
	return ReviewSummary{}, errors.New("GitHub pull request has more than 10000 reviews")
}

func pullRequestTarget(target workerapi.ResourceTarget) (string, string, int64, error) {
	if target.Kind != "pull_request" {
		return "", "", 0, fmt.Errorf("targeted observation requires a pull_request claim, got %q", target.Kind)
	}
	owner, name, ok := strings.Cut(target.Repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", 0, errors.New("repository identity must be owner/name")
	}
	if target.Number == nil || *target.Number < 1 {
		return "", "", 0, errors.New("pull request number must be positive")
	}
	return owner, name, *target.Number, nil
}

func validSHA(value string) bool {
	value = strings.ToLower(value)
	return len(value) >= 40 && len(value) <= 64 && strings.Trim(value, "0123456789abcdef") == ""
}

func normalizedMergeState(value string) string {
	switch value {
	case "behind", "blocked", "clean", "dirty", "draft", "has_hooks", "unstable":
		return value
	default:
		return "unknown"
	}
}

func summarizeCheck(summary *CheckSummary, status string, conclusion *string) {
	if status != "completed" || conclusion == nil || *conclusion == "" {
		summary.Pending++
		return
	}
	switch *conclusion {
	case "success":
		summary.Successful++
	case "neutral", "skipped":
		summary.Skipped++
	default:
		summary.Failed++
	}
}
