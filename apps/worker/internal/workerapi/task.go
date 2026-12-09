package workerapi

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

// TaskAttempt reports worker decisions under execution ownership. It carries
// no reconciliation generation, job lease or per-effect authorization protocol.
type TaskAttempt struct {
	mu            sync.Mutex
	session       *Session
	target        ResourceTarget
	state         workerv1.WorkerTaskState
	report        workerv1.WorkerTaskReport
	mode          workerv1.TaskControlDevelopmentMode
	defaultBranch string
	publication   workerv1.ProjectPublicationPolicy
	carePolicy    workerv1.CarePolicy
	CheckCurrent  func(context.Context) error
	// SettlingPublication marks the first care pass of a PR this worker
	// published. GitHub may still be applying labels, mergeability and check
	// suites, so a baseline that moves during it is re-observed, not failed.
	SettlingPublication bool
	// startBudgets are the durable care budgets this attempt began with. An
	// interrupted attempt reports them again so it spends no care attempt or
	// time limit.
	startBudgets []workerv1.CareBudget
	// previousOutcome is the outcome the task last reported, such as the stops
	// of earlier branch-update attempts.
	previousOutcome *workerv1.TaskOutcome
}

func (session *Session) TaskControl(ctx context.Context) (*workerv1.TaskControl, error) {
	var control *workerv1.TaskControl
	params := &workerv1.GetTaskControlParams{}
	for {
		response, err := session.client.transport.GetTaskControlWithResponse(ctx, session.response.SessionId, params)
		if err != nil {
			return nil, err
		}
		if response.JSON200 == nil {
			return nil, firstAPIError(response.StatusCode(), "issue control", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON503)
		}
		page := response.JSON200
		if err := validateComponent("TaskControl", page); err != nil {
			return nil, err
		}
		if control == nil {
			control = page
		} else {
			if page.Repository != control.Repository || page.DefaultBranch != control.DefaultBranch || page.DevelopmentMode != control.DevelopmentMode || page.Publication != control.Publication || !reflect.DeepEqual(page.Dependencies, control.Dependencies) || !reflect.DeepEqual(page.CarePolicy, control.CarePolicy) {
				return nil, errors.New("issue policy changed during inventory read; retry observation")
			}
			control.Tasks = append(control.Tasks, page.Tasks...)
		}
		if page.NextAfter == nil {
			control.NextAfter = nil
			return control, nil
		}
		if params.After != nil && *page.NextAfter <= *params.After {
			return nil, errors.New("issue inventory cursor did not advance")
		}
		params.After = page.NextAfter
	}
}

func (session *Session) RequestTask(ctx context.Context, kind string, number int64, requestID string) error {
	if number < 1 {
		return errors.New("invalid resource number")
	}
	id, err := uuid.Parse(requestID)
	if err != nil {
		return err
	}
	var request workerv1.TaskRequest
	if err := request.FromTaskSelectionRequest(workerv1.TaskSelectionRequest{ResourceKind: workerv1.TaskSelectionRequestResourceKind(kind), Number: number, RequestId: id}); err != nil {
		return err
	}
	response, err := session.client.transport.RequestTaskWithResponse(ctx, session.response.SessionId, request)
	if err != nil {
		return err
	}
	if response.JSON200 == nil {
		return firstAPIError(response.StatusCode(), "issue request", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON503)
	}
	return validateComponent("WorkerTaskState", response.JSON200)
}

func (session *Session) StartTask(ctx context.Context, target ResourceTarget, control *workerv1.TaskControl, previous *workerv1.WorkerTaskState) (*TaskAttempt, error) {
	if (target.Kind != "issue" && target.Kind != "pull_request") || target.Number == nil || control.Repository != target.Repository {
		return nil, errors.New("explicit repository task required")
	}
	a := &TaskAttempt{session: session, target: target, mode: control.DevelopmentMode, defaultBranch: control.DefaultBranch, publication: control.Publication, carePolicy: control.CarePolicy}
	a.report = workerv1.WorkerTaskReport{ResourceKind: workerv1.WorkerTaskReportResourceKind(target.Kind), AttemptId: uuid.New(), Number: *target.Number, Sequence: 1, Status: "running", RetryLimit: 3, Summary: "Observing current task and prerequisites"}
	if control.Events != nil {
		for _, event := range *control.Events {
			if string(event.ResourceKind) == target.Kind && event.Number != nil && *event.Number == *target.Number {
				cursor := event.Cursor
				a.report.EventCursor = &cursor
			}
		}
	}
	if previous != nil {
		a.report.RetryCount = previous.RetryCount
		a.report.RetryLimit = previous.RetryLimit
		a.report.Publication = previous.Publication
		a.report.RequestId = previous.RequestId
		a.report.Actions = previous.Actions
		a.report.CareBudgets = previous.CareBudgets
		a.report.ObservedHead = previous.ObservedHead
		if previous.CareBudgets != nil {
			a.startBudgets = slices.Clone(*previous.CareBudgets)
		}
		a.previousOutcome = previous.Outcome
	}
	if err := a.send(ctx); err != nil {
		var api *APIError
		var status *HTTPStatusError
		if errors.As(err, &api) && !api.Retryable || errors.As(err, &status) && status.Status < 500 {
			return nil, err
		}
		return a, err
	}
	return a, nil
}

// Replay resumes the exact unacknowledged report after connectivity returns.
func (a *TaskAttempt) Replay(ctx context.Context) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.report.Status != "running", a.send(ctx)
}
func (a *TaskAttempt) HasPublication() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.report.Publication != nil && a.report.Publication.State != "not_published"
}

// Retry the same ordered report after an uncertain HTTP result. A replay cannot
// create another attempt or consume another execution failure.
func (a *TaskAttempt) send(ctx context.Context) error {
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		response, err := a.session.client.transport.ReportWorkerTaskWithResponse(requestCtx, a.session.response.SessionId, a.report)
		cancel()
		if err == nil && response.JSON200 != nil {
			if err = validateComponent("WorkerTaskState", response.JSON200); err != nil {
				return err
			}
			a.state = *response.JSON200
			return nil
		}
		if err == nil {
			err = firstAPIError(response.StatusCode(), "issue report", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON503)
			if response.StatusCode() < 500 {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (a *TaskAttempt) ID() string        { return a.report.AttemptId.String() }
func (a *TaskAttempt) AttemptID() string { return a.ID() }
func (a *TaskAttempt) TaskID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state.TaskId.String()
}
func (a *TaskAttempt) Target() ResourceTarget    { return a.target }
func (a *TaskAttempt) DependencySummary() string { return a.target.Prerequisites }
func (a *TaskAttempt) Heartbeat(ctx context.Context) error {
	control, err := a.session.TaskControl(ctx)
	if err == nil && (control.DefaultBranch != a.defaultBranch || control.Repository != a.target.Repository || control.DevelopmentMode != a.mode || control.Publication != a.publication || !reflect.DeepEqual(control.CarePolicy, a.carePolicy)) {
		return fmt.Errorf("%w: current project policy changed; restart task from current policy", ErrContractIncompatible)
	}
	return err
}
func (a *TaskAttempt) Revalidate(ctx context.Context, revalidator Revalidator) (*FreshTask, error) {
	if revalidator != nil {
		if err := revalidator.Revalidate(ctx, a.target); err != nil {
			return nil, err
		}
	}
	return &FreshTask{task: a}, nil
}
func (a *TaskAttempt) Finish(ctx context.Context, outcome Outcome, revalidator Revalidator) error {
	fresh, err := a.Revalidate(ctx, revalidator)
	if err != nil {
		return err
	}
	return fresh.Complete(ctx, outcome)
}
func (a *TaskAttempt) Complete(ctx context.Context, outcome Outcome) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Status = "completed"
	a.report.Summary = outcome.Summary
	a.report.Outcome = outcomeReport(outcome)
	if a.target.Kind == "pull_request" {
		next := time.Now().Add(time.Minute)
		a.report.NextCheckAt = &next
	}
	if a.target.Kind == "pull_request" && outcome.Handoff != nil && outcome.Handoff.UnresolvedAction != "" {
		a.report.Status = "blocked"
		next := time.Now().Add(HumanWaitRecheck)
		a.report.NextCheckAt = &next
		for _, evidence := range outcome.Evidence {
			if evidence.Kind == EvidenceTest && evidence.Result == EvidenceFailed {
				a.report.RetryCount = min(a.report.RetryCount+1, a.report.RetryLimit)
				code := "verification_failed"
				a.report.FailureCode = &code
				break
			}
		}
	}
	return a.send(ctx)
}

func (a *TaskAttempt) Ineligible(ctx context.Context, reason string) error {
	a.mu.Lock()
	selected := false
	a.report.Selected = &selected
	a.report.Sequence++
	a.report.Status = "completed"
	a.report.Summary = reason
	a.report.NextCheckAt = nil
	err := a.send(ctx)
	a.mu.Unlock()
	return err
}

func (a *TaskAttempt) RecordCompletion(ctx context.Context, state, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.report.Publication == nil {
		return errors.New("completion requires a publication")
	}
	a.report.Sequence++
	a.report.Publication.IssueCompletionState = workerv1.IssuePublicationIssueCompletionState(state)
	a.report.Publication.IssueCompletionReason = &reason
	a.report.Status = "completed"
	a.report.Summary = fmt.Sprintf("https://github.com/%s/pull/%d: %s", a.target.Repository, *a.report.Publication.PullRequestNumber, reason)
	// Completion is terminal; only a hint or the safety recheck observes it again.
	a.report.NextCheckAt = nil
	if state != "completed" {
		next := time.Now().Add(CompletionWaitRecheck)
		a.report.NextCheckAt = &next
	}
	return a.send(ctx)
}

func (a *TaskAttempt) Progress(ctx context.Context, stage string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	summary := fmt.Sprintf("%s #%d: %s", a.target.Kind, a.report.Number, stage)
	if a.report.Summary == summary || a.report.Status != "running" {
		return nil
	}
	a.report.Sequence++
	a.report.Summary = summary
	return a.send(ctx)
}
func (a *TaskAttempt) Wait(ctx context.Context, reason string, until time.Time) (*Disposition, error) {
	return a.WaitOutcome(ctx, reason, until, nil)
}
func (a *TaskAttempt) WaitOutcome(ctx context.Context, reason string, until time.Time, outcome *Outcome) (*Disposition, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Status = "deferred"
	a.report.Summary = reason
	a.report.NextCheckAt = &until
	if outcome != nil {
		a.report.Outcome = outcomeReport(*outcome)
	}
	err := a.send(ctx)
	return &Disposition{Status: "waiting", WaitingReason: &reason, RunAfter: &until}, err
}
func (a *TaskAttempt) Fail(ctx context.Context, failure Failure) (*Disposition, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Status = "blocked"
	if a.target.Kind == "pull_request" {
		next := time.Now().Add(5 * time.Minute)
		a.report.NextCheckAt = &next
	}
	a.report.Summary = failure.Message
	if failure.Action != "" {
		a.report.Summary += ": " + failure.Action
	}
	if summary := []rune(a.report.Summary); len(summary) > 1000 {
		a.report.Summary = string(summary[:999]) + "…"
	}
	a.report.FailureCode = &failure.Code
	// Connectivity and ordinary waits do not spend the implementation budget.
	retry := failure.Category == FailureProvider || failure.Category == FailureNetwork || failure.Category == FailureGitHub || failure.Category == FailureCoordinator
	executionFailed := failure.Category == FailureProvider && (failure.Stage == "agent" || failure.Stage == "verification" || failure.Stage == "commit" || failure.Stage == "execution") || failure.Code == "verification_failed"
	if executionFailed {
		a.report.RetryCount++
	}
	if a.report.RetryCount > a.report.RetryLimit {
		a.report.RetryCount = a.report.RetryLimit
	}
	d := &Disposition{Status: "failed"}
	if failure.Permanent {
		// Neither the retry budget nor a PR recheck may run the task again.
		a.report.RetryCount = a.report.RetryLimit
		a.report.NextCheckAt = nil
	} else if retry && a.report.RetryCount < a.report.RetryLimit {
		until := time.Now().Add(time.Duration(15*(1<<a.report.RetryCount)) * time.Second)
		a.report.Status = "deferred"
		a.report.NextCheckAt = &until
		d.Status = "waiting"
		d.WaitingReason = &failure.Message
		d.RunAfter = &until
	} else if a.target.Kind == "pull_request" && humanWaitCodes[failure.Code] {
		next := time.Now().Add(HumanWaitRecheck)
		a.report.NextCheckAt = &next
	}
	return d, a.send(ctx)
}

// CompletionWaitRecheck is the safety recheck for an issue whose published PR
// waits on a human merge or recovery. Closing the PR or the issue sends a
// repository hint that wakes it sooner; the recheck only covers a missed hint.
const CompletionWaitRecheck = time.Hour

// HumanWaitRecheck is the safety recheck for a PR task parked on a human. A
// repository event hint, a moved head or an explicit request wakes it sooner;
// the recheck only covers a missed webhook.
const HumanWaitRecheck = 6 * time.Hour

// humanWaitCodes are blocked PR failures that another automatic pass would
// only repeat until someone comments, reviews, pushes or relabels the PR.
var humanWaitCodes = map[string]bool{"verification_failed": true, "invalid_conclusion": true, "execution_failed": true}

// AwaitsHuman reports a PR task parked as needs_input or blocked on a failure
// only a human can resolve. Such a task waits for a signal instead of its
// retry budget or a short recheck.
func AwaitsHuman(task *workerv1.WorkerTaskState) bool {
	return task != nil && task.ResourceKind == "pull_request" && task.Status == "blocked" && task.RequestId == nil && (task.FailureCode == nil || humanWaitCodes[*task.FailureCode])
}

// Unavailable records an availability wait, such as a provider usage limit. The
// failure stays visible, but the attempt defers until the given time without
// spending the retry budget.
func (a *TaskAttempt) Unavailable(ctx context.Context, failure Failure, until time.Time) (*Disposition, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Status = "deferred"
	a.report.NextCheckAt = &until
	a.report.Summary = failure.Message
	if summary := []rune(a.report.Summary); len(summary) > 1000 {
		a.report.Summary = string(summary[:999]) + "…"
	}
	a.report.FailureCode = &failure.Code
	return &Disposition{Status: "waiting", WaitingReason: &failure.Message, RunAfter: &until}, a.send(ctx)
}
func (a *TaskAttempt) Interrupt(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Status = "interrupted"
	a.report.Summary = "Execution interrupted; retry from current repository facts"
	// Interruption is not a failure: the next care cycle retries promptly with
	// the retry and care budgets this attempt started with.
	a.report.NextCheckAt = nil
	a.report.FailureCode = nil
	a.restoreCareBudgets()
	return a.send(ctx)
}

// restoreCareBudgets returns budgets reserved by this attempt to their state at
// its start. A budget backing a recorded provider action stays spent, because
// that action may already have reached GitHub.
func (a *TaskAttempt) restoreCareBudgets() {
	if a.report.CareBudgets == nil {
		return
	}
	same := func(b workerv1.CareBudget) func(workerv1.CareBudget) bool {
		return func(v workerv1.CareBudget) bool { return v.Key == b.Key && v.HeadSha == b.HeadSha }
	}
	acted := func(b workerv1.CareBudget) bool {
		return a.report.Actions != nil && slices.ContainsFunc(*a.report.Actions, func(v workerv1.TaskAction) bool {
			return v.Key == b.Key && v.HeadSha == b.HeadSha && v.State != "absent"
		})
	}
	budgets := slices.Clone(a.startBudgets)
	for _, budget := range *a.report.CareBudgets {
		if !acted(budget) {
			continue
		}
		if index := slices.IndexFunc(budgets, same(budget)); index >= 0 {
			budgets[index] = budget
		} else {
			budgets = append(budgets, budget)
		}
	}
	if budgets == nil {
		budgets = []workerv1.CareBudget{}
	}
	a.report.CareBudgets = &budgets
}

// Connectivity alone does not revoke the run. Controller writes still require
// a successful current-owner policy read immediately before each mutation.
func (a *TaskAttempt) Revoked(err error) bool {
	var api *APIError
	return errors.Is(err, ErrContractIncompatible) || errors.As(err, &api) && !api.Retryable
}

func (a *TaskAttempt) CancellationIntent() CancellationIntent {
	id := a.report.AttemptId
	return CancellationIntent{ProjectID: a.session.response.ProjectId, RequestID: id, Target: a.target, TaskAttemptID: id}
}

func (a *TaskAttempt) authorization(ctx context.Context) (EffectAuthorization, error) {
	response, err := a.session.client.transport.CreateControllerAuthorizationWithResponse(ctx, a.session.response.SessionId)
	if err != nil {
		return EffectAuthorization{}, err
	}
	if response.JSON200 == nil {
		return EffectAuthorization{}, firstAPIError(response.StatusCode(), "controller credential", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON422, response.JSON503)
	}
	v := response.JSON200
	if err := validateComponent("ControllerAuthorization", v); err != nil {
		return EffectAuthorization{}, err
	}
	if v.Repository != a.target.Repository || !v.ExpiresAt.After(time.Now()) {
		return EffectAuthorization{}, errors.New("controller credential is not current for this repository")
	}
	auth := EffectAuthorization{Token: v.Token, Repository: v.Repository, ExpiresAt: v.ExpiresAt, Permission: "publication:write"}
	auth.Check = func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !auth.ExpiresAt.After(time.Now()) {
			return errors.New("controller credential expired")
		}
		return a.Heartbeat(ctx)
	}
	return auth, nil
}

func (a *TaskAttempt) ExecutePublication(ctx context.Context, p Publication, executor PublicationExecutor) (*EffectResult, error) {
	if a.target.Kind != "issue" || p.Branch != fmt.Sprintf("dirigent/issue-%d", *a.target.Number) {
		return nil, errors.New("publication branch differs from task")
	}
	if err := a.Heartbeat(ctx); err != nil {
		return nil, err
	}
	if a.mode == "observation_only" || p.Draft != (a.publication.Readiness == "draft") {
		return nil, errors.New("publication violates current project policy")
	}
	if a.CheckCurrent != nil {
		if err := a.CheckCurrent(ctx); err != nil {
			return nil, err
		}
	}
	id := uuid.New()
	a.mu.Lock()
	a.report.Publication = &workerv1.IssuePublication{Id: id, Branch: p.Branch, BaseRef: p.BaseRef, HeadSha: p.HeadSHA, ExpectedHead: p.ExpectedHead, Marker: "<!-- dirigent-publication:" + id.String() + " -->", State: "pending", IssueCompletionState: "awaiting_merge"}
	a.report.Sequence++
	err := a.send(ctx)
	marker := a.report.Publication.Marker
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	identity := ""
	for attempt := 0; attempt < 2; attempt++ {
		auth, authErr := a.authorization(ctx)
		if authErr != nil {
			return nil, authErr
		}
		identity, err = executor.Publish(ctx, a.target, p, marker, auth)
		var rejected interface{ AuthorizationRejected() bool }
		if !errors.As(err, &rejected) || !rejected.AuthorizationRejected() {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	number, err := strconv.ParseInt(strings.TrimPrefix(identity, "github-pr:"), 10, 64)
	if err != nil || number < 1 {
		return nil, errors.New("publication did not return a PR identity")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.Sequence++
	a.report.Publication.State = "published"
	a.report.Publication.PullRequestNumber = &number
	if err := a.send(ctx); err != nil {
		return nil, err
	}
	return &EffectResult{Status: "succeeded", ProviderIdentity: identity}, nil
}

func (a *TaskAttempt) RecoverPublication(ctx context.Context, executor PublicationExecutor) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.report.Publication
	if p == nil || p.State == "not_published" {
		return 0, nil
	}
	// Only an explicit request reconsiders a published PR; a closed one whose
	// branch is gone is retired so the issue can be implemented again.
	if p.State == "published" && p.PullRequestNumber != nil && a.report.RequestId == nil {
		return *p.PullRequestNumber, nil
	}
	if err := a.Heartbeat(ctx); err != nil {
		return 0, err
	}
	recovery, ok := executor.(PublicationRecoveryExecutor)
	if !ok {
		return 0, errors.New("publication inspection adapter missing")
	}
	auth, err := a.authorization(ctx)
	if err != nil {
		return 0, err
	}
	number, err := recovery.RecoverPublication(ctx, a.target, workerv1.IssuePublication{Id: p.Id, Branch: p.Branch, BaseRef: p.BaseRef, HeadSha: p.HeadSha, Marker: p.Marker, PullRequestNumber: p.PullRequestNumber}, auth)
	if err != nil {
		return 0, err
	}
	a.report.Sequence++
	if number > 0 {
		p.State = "published"
		p.PullRequestNumber = &number
	} else {
		p.State = "not_published"
		p.PullRequestNumber = nil
	}
	return number, a.send(ctx)
}
