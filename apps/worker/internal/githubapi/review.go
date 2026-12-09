package githubapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// LatestReview returns the newest Review round Dirigent published on the pull
// request, recognized by its marker on a review Dirigent authored.
func (f *FeedbackContext) LatestReview() (round int, change, url string, ok bool) {
	if f == nil {
		return 0, "", "", false
	}
	for _, item := range f.Items {
		if item.Source != "reviews" || !item.Own {
			continue
		}
		if r, c, marked := workerapi.ParseReviewMarker(item.Body); marked && r >= round {
			round, change, url, ok = r, c, item.URL, true
		}
	}
	return round, change, url, ok
}

// LatestReviewItem returns the newest marked Review round Dirigent published,
// with the head it was published on.
func (f *FeedbackContext) LatestReviewItem() *Feedback {
	_, _, url, ok := f.LatestReview()
	if !ok {
		return nil
	}
	for i := range f.Items {
		if f.Items[i].Source == "reviews" && f.Items[i].Own && f.Items[i].URL == url {
			return &f.Items[i]
		}
	}
	return nil
}

// ReviewHead is the head a review was published on, when GitHub reports it.
func (f Feedback) ReviewHead() string {
	if f.Commit == nil {
		return ""
	}
	return f.Commit.OID
}

// ReviewRounds counts the Review rounds Dirigent published on the pull
// request: the distinct rounds of its marked reviews. No counter is stored
// elsewhere, so the count survives restarts and discarded workspaces.
func (f *FeedbackContext) ReviewRounds() int {
	if f == nil {
		return 0
	}
	rounds := map[int]bool{}
	for _, item := range f.Items {
		if item.Source != "reviews" || !item.Own {
			continue
		}
		if r, _, marked := workerapi.ParseReviewMarker(item.Body); marked {
			rounds[r] = true
		}
	}
	return len(rounds)
}

// BudgetSlot returns the slot of the one guidance request Dirigent publishes
// when the Review round budget is spent. It exists only then.
func (f *FeedbackContext) BudgetSlot() *Feedback {
	if f == nil {
		return nil
	}
	for i := range f.Items {
		if f.Items[i].Source == "budget" {
			return &f.Items[i]
		}
	}
	return nil
}

// budgetSlot is keyed on the latest marked review, so it stays the same
// across repair pushes, rebases and restarts while the budget is spent.
func budgetSlot(f FeedbackContext, repository string, number int64) (Feedback, bool) {
	if f.ReviewRounds() < workerapi.ReviewRoundBudget {
		return Feedback{}, false
	}
	_, _, url, _ := f.LatestReview()
	latest := ""
	for _, item := range f.Items {
		if item.Source == "reviews" && item.Own && item.URL == url {
			latest = item.ID
		}
	}
	target := fmt.Sprintf("%x", sha256.Sum256([]byte(repository+"\x00review-budget\x00"+strconv.FormatInt(number, 10)+"\x00"+latest)))
	return Feedback{Target: target, Source: "budget", CanRespond: true, FeedbackComment: FeedbackComment{ID: "budget", URL: url, Body: "Review round budget is spent"}}, true
}

// BotFeedback reports an unanswered revision from an Allowed bot reviewer.
// Only allowlisted bots can be answered, and Dirigent's own finding threads
// are Review findings, not bot feedback.
func (item Feedback) BotFeedback() bool {
	return item.Finding == "" && !item.Own && item.Author.Type == "Bot" && item.Source != "pr" && item.Source != "budget" && item.CanRespond && !item.Responded
}

// UnansweredBotFeedback returns the unanswered Allowed bot reviewer feedback.
func (f *FeedbackContext) UnansweredBotFeedback() []Feedback {
	if f == nil {
		return nil
	}
	items := []Feedback{}
	for _, item := range f.Items {
		if item.BotFeedback() {
			items = append(items, item)
		}
	}
	return items
}

// WithoutBotFeedback returns the context without unanswered Allowed bot
// reviewer feedback, for a repair pass that may not answer it.
func (f *FeedbackContext) WithoutBotFeedback() *FeedbackContext {
	if f == nil {
		return nil
	}
	return &FeedbackContext{Items: slices.DeleteFunc(slices.Clone(f.Items), Feedback.BotFeedback)}
}

// UnansweredBesidesBots reports feedback or a Review finding care may still
// answer, other than Allowed bot reviewer feedback.
func (f *FeedbackContext) UnansweredBesidesBots() bool {
	if f == nil {
		return false
	}
	for _, item := range f.Items {
		if item.Source != "pr" && item.Source != "budget" && item.CanRespond && !item.Responded && !item.BotFeedback() {
			return true
		}
	}
	return false
}

// Unanswered reports feedback or a Review finding care may still answer.
func (f *FeedbackContext) Unanswered() bool {
	if f == nil {
		return false
	}
	for _, item := range f.Items {
		if item.Source != "pr" && item.Source != "budget" && item.CanRespond && !item.Responded {
			return true
		}
	}
	return false
}

func reviewAuthorization(t workerapi.ResourceTarget, auth workerapi.EffectAuthorization, write bool) error {
	permission := "review:read"
	if write || auth.Permission == "review:write" {
		permission = "review:write"
	}
	if t.Kind != "pull_request" {
		return errors.New("review requires a PR controller credential")
	}
	return validateEffectAuthorization(t, auth, permission, "review")
}

// publishedReview returns the review that carries the action's effect marker
// or the round's review marker, whichever wording it was published with.
func publishedReview(feedback FeedbackContext, review workerapi.ReviewPublication, marker string) string {
	round := workerapi.ReviewMarker(review.Round, review.Change)
	for _, item := range feedback.Items {
		if item.Source == "reviews" && item.Own && (marker != "" && strings.Contains(item.Body, marker) || strings.Contains(item.Body, round)) {
			return item.URL
		}
	}
	return ""
}

func (p *FeedbackProvider) InspectReview(ctx context.Context, target workerapi.ResourceTarget, review workerapi.ReviewPublication, marker string, auth workerapi.EffectAuthorization) (string, bool, error) {
	if err := reviewAuthorization(target, auth, false); err != nil {
		return "", false, err
	}
	feedback, err := p.context(ctx, target, auth)
	if err != nil {
		return "", false, err
	}
	identity := publishedReview(feedback, review, marker)
	return identity, identity != "", nil
}

// RecheckReview confirms the review still covers the current head and base
// and that no review of this round was published meanwhile.
func (p *FeedbackProvider) RecheckReview(ctx context.Context, target workerapi.ResourceTarget, review workerapi.ReviewPublication, auth workerapi.EffectAuthorization) error {
	if p.CheckLocalPolicy != nil {
		if err := p.CheckLocalPolicy(); err != nil {
			return err
		}
	}
	if err := review.Validate(); err != nil {
		return err
	}
	if err := reviewAuthorization(target, auth, true); err != nil {
		return err
	}
	observer := &Observer{revalidator: &Revalidator{apiRoot: p.apiRoot, client: p.client, token: auth.Token}}
	if err := observer.revalidateCare(ctx, target, review.HeadSHA, review.BaseSHA, false, true); err != nil {
		return err
	}
	feedback, err := p.context(ctx, target, auth)
	if err != nil {
		return err
	}
	if round, _, _, ok := feedback.LatestReview(); ok && round >= review.Round || feedback.ReviewRounds() >= workerapi.ReviewRoundBudget {
		return ErrStaleResource
	}
	for _, reopen := range review.Reopened {
		if _, err := reopenable(feedback, review.Round, reopen); err != nil {
			return err
		}
	}
	return nil
}

// reopenable returns the finding a Review round reopens: a finding thread
// Dirigent opened and answered as addressed, or one this round already
// reopened before its review was published.
func reopenable(feedback FeedbackContext, round int, reopen workerapi.ReviewReopen) (*Feedback, error) {
	for i := range feedback.Items {
		item := &feedback.Items[i]
		if item.Thread != reopen.Thread || item.Finding == "" {
			continue
		}
		if item.Finding != reopen.Finding {
			return nil, ErrStaleResource
		}
		if reopened(feedback, item, round) || item.Disposition == workerapi.FindingAddressed {
			return item, nil
		}
		return nil, ErrStaleResource
	}
	return nil, ErrStaleResource
}

// reopened reports whether round already posted its reopen reply in the
// finding's thread and that reopen is still unanswered. A reopen reply the
// finding was answered after belongs to an earlier attempt of the round, so a
// retried round reopens the re-addressed finding again.
func reopened(feedback FeedbackContext, finding *Feedback, round int) bool {
	var current *Feedback
	for i := range feedback.Items {
		item := &feedback.Items[i]
		if item.Thread == finding.Thread && item.Finding == finding.Finding {
			current = item
			break
		}
	}
	if current == nil || !current.Reopened || current.Responded {
		return false
	}
	marker := workerapi.ReopenMarker(finding.Finding, round)
	for _, item := range feedback.Items {
		if item.Own && item.Thread == finding.Thread && strings.Contains(item.Body, marker) {
			return true
		}
	}
	return false
}

func threadOpen(feedback FeedbackContext, thread string) bool {
	for _, item := range feedback.Items {
		if item.Thread == thread {
			return !item.Resolved
		}
	}
	return false
}

// ReopenBody is the reply that reopens an addressed finding found unfixed.
func ReopenBody(round int, reopen workerapi.ReviewReopen) string {
	return fmt.Sprintf("**Reopened by Dirigent review, round %d, as blocking**\n\nThis finding was answered as addressed, but it is not fixed.\n\n%s\n\n%s", round, reopen.Body, workerapi.ReopenMarker(reopen.Finding, round))
}

// reopenFindings reopens each addressed finding the round found unfixed on its
// own thread: the thread is unresolved first and then answered with the reopen
// reply. A pass stopped between the two leaves an answered, unresolved thread
// that the next pass resolves again before it reviews the change once more.
func (p *FeedbackProvider) reopenFindings(ctx context.Context, target workerapi.ResourceTarget, review workerapi.ReviewPublication, auth workerapi.EffectAuthorization) error {
	if len(review.Reopened) == 0 {
		return nil
	}
	feedback, err := p.context(ctx, target, auth)
	if err != nil {
		return err
	}
	provider := &MaintenanceProvider{Root: p.apiRoot.String()}
	for _, reopen := range review.Reopened {
		finding, err := reopenable(feedback, review.Round, reopen)
		if err != nil {
			return err
		}
		if err := auth.Check(ctx); err != nil {
			return err
		}
		if err := reviewAuthorization(target, auth, true); err != nil {
			return err
		}
		if finding.Resolved {
			var result struct {
				Unresolve struct {
					Thread struct {
						ID       string `json:"id"`
						Resolved bool   `json:"isResolved"`
					} `json:"thread"`
				} `json:"unresolveReviewThread"`
			}
			err := provider.graphQL(ctx, auth.Token, `mutation($id:ID!){unresolveReviewThread(input:{threadId:$id}){thread{id isResolved}}}`, map[string]any{"id": finding.Thread}, &result)
			if err != nil || result.Unresolve.Thread.ID != finding.Thread || result.Unresolve.Thread.Resolved {
				// A lost response may still have unresolved the thread.
				current, inspectErr := p.context(ctx, target, auth)
				if inspectErr != nil || !threadOpen(current, finding.Thread) {
					return errors.Join(err, inspectErr, errors.New("reopening the finding thread is unconfirmed; inspect before retry"))
				}
			}
		}
		if reopened(feedback, finding, review.Round) {
			continue
		}
		var response struct {
			Reply struct {
				Comment struct {
					URL string `json:"url"`
				} `json:"comment"`
			} `json:"addPullRequestReviewThreadReply"`
		}
		err = provider.graphQL(ctx, auth.Token, `mutation($thread:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$thread,body:$body}){comment{url}}}`, map[string]any{"thread": finding.Thread, "body": ReopenBody(review.Round, reopen)}, &response)
		if err != nil || response.Reply.Comment.URL == "" {
			// A lost response may still have posted the reply.
			current, inspectErr := p.context(ctx, target, auth)
			if inspectErr != nil || !reopened(current, finding, review.Round) {
				return errors.Join(err, inspectErr, errors.New("reopen reply is unconfirmed; inspect before retry"))
			}
		}
	}
	return nil
}

// ReviewBody is the published body of a Review round: its summary, the
// findings that could not be anchored to a diff line, and its markers.
func ReviewBody(review workerapi.ReviewPublication, marker string) string {
	var body strings.Builder
	fmt.Fprintf(&body, "**Dirigent review, round %d**\n\n%s\n", review.Round, review.Summary)
	if len(review.Findings) == 0 && len(review.Reopened) == 0 {
		body.WriteString("\nNo findings.\n")
	}
	if len(review.Reopened) > 0 {
		fmt.Fprintf(&body, "\nReopened %d addressed findings that are not fixed; each is answered on its own thread.\n", len(review.Reopened))
	}
	for _, finding := range review.Findings {
		if finding.Line > 0 {
			continue
		}
		location := ""
		if finding.Path != "" {
			location = " in `" + finding.Path + "`"
		}
		fmt.Fprintf(&body, "\n- **%s · %s**%s: %s %s\n", finding.Severity, finding.Category, location, finding.Body, workerapi.FindingMarker(finding.ID, finding.Severity))
	}
	fmt.Fprintf(&body, "\n%s\n%s", workerapi.ReviewMarker(review.Round, review.Change), marker)
	return body.String()
}

// FindingBody is the root comment of a Review finding thread.
func FindingBody(finding workerapi.ReviewFinding) string {
	return fmt.Sprintf("**%s · %s**\n\n%s\n\n%s", finding.Severity, finding.Category, finding.Body, workerapi.FindingMarker(finding.ID, finding.Severity))
}

// PublishReview posts the round as one comment-type review on the reviewed
// head: GitHub does not let a pull request's author approve or request
// changes on it. Anchored findings become inline threads.
func (p *FeedbackProvider) PublishReview(ctx context.Context, target workerapi.ResourceTarget, review workerapi.ReviewPublication, marker string, auth workerapi.EffectAuthorization) (string, error) {
	if auth.Check == nil || !strings.HasPrefix(marker, "<!-- dirigent-effect:") {
		return "", errors.New("review requires controller authority and a recorded action")
	}
	if err := p.RecheckReview(ctx, target, review, auth); err != nil {
		return "", err
	}
	owner, repo, number, err := pullRequestTarget(target)
	if err != nil {
		return "", err
	}
	type comment struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Side string `json:"side"`
		Body string `json:"body"`
	}
	comments := []comment{}
	for _, finding := range review.Findings {
		if finding.Line > 0 {
			comments = append(comments, comment{Path: finding.Path, Line: finding.Line, Side: "RIGHT", Body: FindingBody(finding)})
		}
	}
	data, err := json.Marshal(map[string]any{"commit_id": review.HeadSHA, "event": "COMMENT", "body": ReviewBody(review, marker), "comments": comments})
	if err != nil {
		return "", err
	}
	// Reopens apply before the review that records the round, so a review
	// recognized by its marker always had its reopens applied.
	if err := p.reopenFindings(ctx, target, review, auth); err != nil {
		return "", err
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if err := reviewAuthorization(target, auth, true); err != nil {
		return "", err
	}
	endpoint := *p.apiRoot
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls/" + strconv.FormatInt(number, 10) + "/reviews"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	p.authorize(request, auth.Token)
	request.Header.Set("Content-Type", "application/json")
	var response struct {
		URL string `json:"html_url"`
	}
	err = p.performJSON(request, &response)
	identity := response.URL
	// An accepted review may lose its response. It is recognized by its marker
	// before the caller can start another attempt.
	if err != nil || identity == "" {
		var definite *workerapi.DefiniteProviderError
		if errors.As(err, &definite) {
			return "", err
		}
		current, inspectErr := p.context(ctx, target, auth)
		if inspectErr == nil {
			identity = publishedReview(current, review, marker)
		}
		if identity == "" {
			return "", errors.Join(err, inspectErr, errors.New("review publication is unconfirmed; inspect before retry"))
		}
	}
	return identity, nil
}
