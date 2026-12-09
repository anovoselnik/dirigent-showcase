package workerapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ReviewPublication is one Review round: a comment-type review under
// Dirigent's identity with one inline thread per anchored finding. Change is
// the identity of the reviewed change it covers.
type ReviewPublication struct {
	Round            int
	Change           string
	HeadSHA, BaseSHA string
	Summary          string
	Findings         []ReviewFinding
	// Reopened lists addressed findings of earlier rounds that this round
	// found unfixed. Each reopens its own thread instead of opening a new one.
	Reopened []ReviewReopen
}

// ReviewReopen reopens the thread of an earlier addressed Review finding as a
// blocking finding, with Body as the reply that says why.
type ReviewReopen struct {
	Thread, Finding, Body string
}

// ReviewFinding is one published Review finding. Line 0 places it in the
// review body; otherwise it opens a thread on that line of the new version.
type ReviewFinding struct {
	ID, Path, Severity, Category, Body string
	Line                               int
}

// ReviewRoundBudget is the number of Review rounds per pull request. It is a
// constant, not a setting.
const ReviewRoundBudget = 3

var (
	reviewSHA     = regexp.MustCompile(`^[a-f0-9]{40}$`)
	reviewChange  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	findingID     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	reviewPattern = regexp.MustCompile(`<!-- dirigent-review:([1-9][0-9]{0,2}):([a-f0-9]{64}) -->`)
)

func (p ReviewPublication) Validate() error {
	if p.Round < 1 || p.Round > 999 || !reviewChange.MatchString(p.Change) || !reviewSHA.MatchString(p.HeadSHA) || !reviewSHA.MatchString(p.BaseSHA) || strings.TrimSpace(p.Summary) == "" || len(p.Summary) > 4000 || strings.Contains(p.Summary, "<!-- dirigent-") || len(p.Findings) > 20 {
		return errors.New("invalid review publication")
	}
	seen := map[string]bool{}
	for _, finding := range p.Findings {
		if !findingID.MatchString(finding.ID) || seen[finding.ID] || finding.Severity != FindingBlocking && finding.Severity != FindingSuggestion || !slices.Contains([]string{"spec", "correctness", "standards", "tests"}, finding.Category) || strings.TrimSpace(finding.Body) == "" || len(finding.Body) > 4000 || strings.Contains(finding.Body, "<!-- dirigent-") || finding.Line < 0 || finding.Line > 0 && (finding.Path == "" || len(finding.Path) > 500) {
			return errors.New("invalid review finding")
		}
		seen[finding.ID] = true
	}
	if len(p.Reopened) > 20 {
		return errors.New("invalid review publication")
	}
	threads := map[string]bool{}
	for _, reopen := range p.Reopened {
		if reopen.Thread == "" || len(reopen.Thread) > 200 || threads[reopen.Thread] || !findingID.MatchString(reopen.Finding) || strings.TrimSpace(reopen.Body) == "" || len(reopen.Body) > 4000 || strings.Contains(reopen.Body, "<!-- dirigent-") {
			return errors.New("invalid reopened finding")
		}
		threads[reopen.Thread] = true
	}
	return nil
}

// ReviewMarker marks a published Review round with its round number and the
// identity of the reviewed change, like the other effect markers.
func ReviewMarker(round int, change string) string {
	return "<!-- dirigent-review:" + strconv.Itoa(round) + ":" + change + " -->"
}

// ParseReviewMarker returns the round and reviewed change a body is marked with.
func ParseReviewMarker(body string) (round int, change string, ok bool) {
	match := reviewPattern.FindStringSubmatch(body)
	if match == nil {
		return 0, "", false
	}
	round, _ = strconv.Atoi(match[1])
	return round, match[2], true
}

type ReviewExecutor interface {
	RecheckReview(context.Context, ResourceTarget, ReviewPublication, EffectAuthorization) error
	PublishReview(context.Context, ResourceTarget, ReviewPublication, string, EffectAuthorization) (string, error)
	InspectReview(context.Context, ResourceTarget, ReviewPublication, string, EffectAuthorization) (string, bool, error)
}

// ExecuteReview publishes one Review round. A review is feedback Dirigent
// posts on the pull request, so it needs the same permission as a reply. The
// action identity depends only on the round and reviewed change, so a fresh
// reviewer's different wording still finds a review whose response was lost.
func (a *TaskAttempt) ExecuteReview(ctx context.Context, p ReviewPublication, executor ReviewExecutor) (*EffectResult, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if executor == nil || a.target.Kind != "pull_request" {
		return nil, errors.New("review requires a PR controller")
	}
	if !a.ReviewPermitted() {
		return nil, errors.New("current project policy does not permit publishing a review")
	}
	key := fmt.Sprintf("review:%d:%d:%s", *a.target.Number, p.Round, p.Change)
	return a.executeCareAction(ctx, key, "publish_review", "", p.HeadSHA, p.HeadSHA, "", "review", reviewAdapter{p, executor})
}

// ReviewPermitted reports whether the project lets care publish feedback and
// repair: only pull requests Dirigent may repair are reviewed.
func (a *TaskAttempt) ReviewPermitted() bool {
	return a.mode != "observation_only" && slices.Contains(a.carePolicy.AllowedKinds, "reply_feedback") && slices.Contains(a.carePolicy.AllowedKinds, "repair_pull_request")
}

type reviewAdapter struct {
	p        ReviewPublication
	executor ReviewExecutor
}

func (a reviewAdapter) Recheck(ctx context.Context, t ResourceTarget, auth EffectAuthorization) error {
	return a.executor.RecheckReview(ctx, t, a.p, auth)
}
func (a reviewAdapter) Apply(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, error) {
	return a.executor.PublishReview(ctx, t, a.p, marker, auth)
}
func (a reviewAdapter) Inspect(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, bool, error) {
	return a.executor.InspectReview(ctx, t, a.p, marker, auth)
}
