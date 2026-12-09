package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// issueLoop observes once at startup and at a bounded cadence. The scheduler
// supplies its single execution slot; waiting issues yield it immediately.
type issueLoop struct {
	provider        *githubapi.IssueProvider
	repository      string
	nextObservation time.Time
	execute         issueExecution
	pending         *workerapi.TaskAttempt
	observeNow      atomic.Bool
	candidates      []githubapi.IssueCandidate
	eligibilityAt   map[int64]time.Time
	// completionCheckedAt records the last unchanged observation of a settled
	// completion, which creates no attempt and so no LastAttemptAt.
	completionCheckedAt map[int64]time.Time
	// warn journals prerequisite text the worker does not honour.
	warn func(attempt *workerapi.TaskAttempt, message string)
	// maxOpenPullRequests holds automatic intake of new issues while that many
	// Dirigent pull requests await merge; zero means no limit.
	maxOpenPullRequests int
	// intake journals when the open pull request limit holds or releases intake.
	intake  func(held bool, open, limit int)
	holding bool
}

func (loop *issueLoop) Wake() { loop.observeNow.Store(true) }

// Pending reports a started attempt whose latest report is unacknowledged.
func (loop *issueLoop) Pending() bool { return loop.pending != nil }

func (loop *issueLoop) Next(ctx context.Context, session *workerapi.Session) (*workerapi.TaskAttempt, error) {
	if loop.pending != nil {
		terminal, err := loop.pending.Replay(ctx)
		if err != nil {
			// A report the coordinator refuses outright is never accepted
			// later; keeping it would replay the refusal on every poll.
			if workerapi.ReportRefused(err) {
				loop.pending = nil
			}
			return nil, err
		}
		attempt := loop.pending
		loop.pending = nil
		if terminal {
			return nil, nil
		}
		return loop.prepare(ctx, attempt)
	}
	refresh := loop.observeNow.Swap(false) || !time.Now().Before(loop.nextObservation)
	control, err := session.TaskControl(ctx)
	if err != nil {
		return nil, err
	}
	if control.Repository != loop.repository {
		return nil, errors.New("issue policy repository changed")
	}
	completed := 0
	for i := range control.Tasks {
		task := &control.Tasks[i]
		if task.ResourceKind != "issue" {
			continue
		}
		if task.Publication == nil || task.Publication.State != "published" || task.Status != "completed" || task.RequestId != nil {
			continue
		}
		hint := resourceHint(control, "issue", task.Number)
		settled := task.Publication.IssueCompletionState == "completed"
		if settled && hint == nil && !loop.completionRecheckDue(task) || !settled && task.NextCheckAt != nil && task.NextCheckAt.After(time.Now()) && hint == nil {
			continue
		}
		state, reason, err := loop.provider.IssueCompletion(ctx, loop.repository, control.DefaultBranch, *task)
		if err != nil {
			return nil, err
		}
		if settled && state == "completed" {
			// An unchanged terminal fact is observed, never recorded again.
			if loop.completionCheckedAt == nil {
				loop.completionCheckedAt = map[int64]time.Time{}
			}
			loop.completionCheckedAt[task.Number] = time.Now()
			if err := consumeHint(ctx, session, control, "issue", task.Number); err != nil {
				return nil, err
			}
			completed++
			if completed == 25 {
				break
			}
			continue
		}
		target := workerapi.ResourceTarget{Repository: loop.repository, Kind: "issue", Number: &task.Number}
		attempt, err := session.StartTask(ctx, target, control, task)
		if err != nil {
			if attemptLimitRefused(err) {
				continue
			}
			loop.pending = attempt
			return nil, err
		}
		if err := attempt.RecordCompletion(ctx, state, reason); err != nil {
			if attempt != nil {
				loop.pending = attempt
			}
			return nil, err
		}
		completed++
		if completed == 25 {
			break
		}
	}
	if control.DevelopmentMode == "observation_only" {
		return nil, nil
	}
	if err := loop.inventory(ctx, control, refresh); err != nil {
		return nil, err
	}
	candidates := []githubapi.IssueCandidate{}
	if control.DevelopmentMode == "automatic" {
		candidates = append(candidates, loop.candidates...)
	}
	if control.Events != nil {
		for _, hint := range *control.Events {
			if hint.ResourceKind != "issue" || hint.Number == nil {
				continue
			}
			if control.DevelopmentMode == "supervised" {
				manual := false
				for _, task := range control.Tasks {
					manual = manual || task.ResourceKind == "issue" && task.Number == *hint.Number && (task.Manual || task.RequestId != nil)
				}
				if !manual {
					if err := session.ConsumeEvents(ctx, []workerv1.RepositoryEventHint{hint}); err != nil {
						return nil, err
					}
					continue
				}
			}
			found := false
			for _, candidate := range candidates {
				found = found || candidate.Number == *hint.Number
			}
			if !found {
				candidates = append(candidates, githubapi.IssueCandidate{Number: *hint.Number})
			}
		}
	}
	states := map[int64]*workerv1.WorkerTaskState{}
	for i := range control.Tasks {
		if control.Tasks[i].ResourceKind != "issue" {
			continue
		}
		states[control.Tasks[i].Number] = &control.Tasks[i]
		if control.Tasks[i].RequestId != nil || control.Tasks[i].Status != "completed" || control.Tasks[i].Publication != nil && control.Tasks[i].Publication.State == "pending" {
			if control.DevelopmentMode == "supervised" && !control.Tasks[i].Manual && control.Tasks[i].RequestId == nil {
				continue
			}
			found := false
			for _, candidate := range candidates {
				found = found || candidate.Number == control.Tasks[i].Number
			}
			if !found {
				candidates = append(candidates, githubapi.IssueCandidate{Number: control.Tasks[i].Number})
			}
		}
	}
	// Interrupted work precedes new work without restoring its computation.
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := states[candidates[i].Number], states[candidates[j].Number]
		if (a != nil && a.RequestId != nil) != (b != nil && b.RequestId != nil) {
			return a != nil && a.RequestId != nil
		}
		if (a != nil && a.Status == "interrupted") != (b != nil && b.Status == "interrupted") {
			return a != nil && a.Status == "interrupted"
		}
		if candidates[i].Priority() != candidates[j].Priority() {
			return candidates[i].Priority() < candidates[j].Priority()
		}
		return candidates[i].Number < candidates[j].Number
	})
	var observationErr error
	inspected := 0
	open := openPullRequests(control)
	atLimit := loop.maxOpenPullRequests > 0 && open >= loop.maxOpenPullRequests
	held := false
	defer func() {
		// At the limit without new work considered, the journaled state stands.
		if atLimit && !held {
			return
		}
		if held != loop.holding && loop.intake != nil {
			loop.intake(held, open, loop.maxOpenPullRequests)
		}
		loop.holding = held
	}()
	for _, candidate := range candidates {
		previous := states[candidate.Number]
		hint := resourceHint(control, "issue", candidate.Number)

		if previous != nil && previous.RequestId == nil && (previous.Status == "completed" || previous.Status == "blocked") && (previous.Selected == nil || *previous.Selected) {
			if loop.eligibilityAt == nil {
				loop.eligibilityAt = map[int64]time.Time{}
			}
			if hint != nil || !time.Now().Before(loop.eligibilityAt[candidate.Number]) {
				if inspected >= 25 {
					return nil, nil
				}
				inspected++
				current, err := loop.provider.IssueCandidate(ctx, loop.repository, candidate.Number)
				if err != nil {
					return nil, err
				}
				loop.eligibilityAt[candidate.Number] = time.Now().Add(time.Minute)
				if previous.Publication == nil && !attemptLimited(previous) && (current.State != "open" || !previous.Manual && control.DevelopmentMode == "automatic" && !current.Ready()) {
					target := workerapi.ResourceTarget{Repository: loop.repository, Kind: "issue", Number: &candidate.Number}
					attempt, err := session.StartTask(ctx, target, control, previous)
					if err != nil {
						if attemptLimitRefused(err) {
							continue
						}
						loop.pending = attempt
						return nil, err
					}
					if err := attempt.Ineligible(ctx, "Issue closed or removed from selection"); err != nil {
						loop.pending = attempt
						return nil, err
					}
					continue
				}
			}
			if err := consumeHint(ctx, session, control, "issue", candidate.Number); err != nil {
				return nil, err
			}
			continue
		}
		if !taskDue(previous, hint, false) {
			if err := consumeHint(ctx, session, control, "issue", candidate.Number); err != nil {
				return nil, err
			}
			continue
		}
		// The hint stays due, so held work starts once a pull request settles.
		if atLimit && newAutomaticIssue(control, previous) {
			held = true
			continue
		}
		attempt, err := loop.Select(ctx, session, control, candidate.Number, previous)
		if err != nil {
			if attempt != nil {
				loop.pending = attempt
			}
			if loop.pending != nil {
				return nil, err
			}
			if observationUnavailable(err) {
				return nil, err
			}
			observationErr = err
			continue
		}
		if attempt != nil {
			return attempt, nil
		}
	}
	return nil, observationErr
}

// openPullRequests counts issue publications whose pull request may still
// await merge, including a publication in flight.
func openPullRequests(control *workerv1.TaskControl) int {
	open := 0
	for _, task := range control.Tasks {
		if task.ResourceKind == "issue" && task.Publication != nil && task.Publication.State != "not_published" && task.Publication.IssueCompletionState == "awaiting_merge" {
			open++
		}
	}
	return open
}

// newAutomaticIssue reports label-selected work that would publish a new pull
// request. Explicit requests and existing publications are never held.
func newAutomaticIssue(control *workerv1.TaskControl, previous *workerv1.WorkerTaskState) bool {
	if control.DevelopmentMode != "automatic" {
		return false
	}
	return previous == nil || !previous.Manual && previous.RequestId == nil && (previous.Publication == nil || previous.Publication.State == "not_published")
}

// completionRecheck bounds how long a settled completion goes unobserved when
// no repository hint arrives for its issue.
const completionRecheck = 24 * time.Hour

func (loop *issueLoop) completionRecheckDue(task *workerv1.WorkerTaskState) bool {
	last := loop.completionCheckedAt[task.Number]
	if task.LastAttemptAt != nil && task.LastAttemptAt.After(last) {
		last = *task.LastAttemptAt
	}
	return !time.Now().Before(last.Add(completionRecheck))
}

func (loop *issueLoop) Select(ctx context.Context, session *workerapi.Session, control *workerv1.TaskControl, number int64, previous *workerv1.WorkerTaskState) (*workerapi.TaskAttempt, error) {
	if control.DevelopmentMode == "observation_only" {
		return nil, errors.New("observation-only projects cannot implement issues")
	}
	loop.provider.RequireReady = control.DevelopmentMode == "automatic" && (previous == nil || !previous.Manual && previous.RequestId == nil)
	target := workerapi.ResourceTarget{Repository: loop.repository, Kind: "issue", Number: &number, DefaultBranch: control.DefaultBranch}
	snapshot, err := loop.provider.ObserveIssueTarget(ctx, target)
	if err != nil {
		var ineligible *githubapi.IssueIneligible
		if errors.As(err, &ineligible) {
			for i, candidate := range loop.candidates {
				if candidate.Number == number {
					loop.candidates = append(loop.candidates[:i], loop.candidates[i+1:]...)
					break
				}
			}
			return nil, consumeHint(ctx, session, control, "issue", number)
		}
		return nil, err
	}
	target.ObservedBaseline = snapshot.Baseline
	attempt, err := session.StartTask(ctx, target, control, previous)
	if err != nil && attemptLimitRefused(err) {
		return nil, nil
	}
	warned := ""
	// Only label selection skips a parent spec; an explicit request is honoured.
	selectedByLabel := loop.provider.RequireReady
	check := func(ctx context.Context) error {
		current, err := session.TaskControl(ctx)
		if err != nil {
			return err
		}
		if current.DevelopmentMode != control.DevelopmentMode || current.Publication != control.Publication {
			return errors.New("issue publication policy changed")
		}
		snapshot, err := loop.provider.LoadIssue(ctx, target)
		if err != nil {
			return err
		}
		if selectedByLabel {
			children, err := loop.provider.ParentSpecChildren(ctx, target.Repository, number, snapshot.SubIssues)
			if err != nil {
				return err
			}
			if len(children) > 0 {
				return &githubapi.IssueParentSpec{Number: number, Children: children}
			}
		}
		unsupported, err := loop.provider.CheckIssuePrerequisites(ctx, target, snapshot.Body, current)
		if err != nil {
			return err
		}
		if message := unsupportedBlockersWarning(unsupported); message != "" && message != warned && loop.warn != nil {
			warned = message
			loop.warn(attempt, message)
		}
		return nil
	}
	if attempt == nil {
		return nil, err
	}
	attempt.CheckCurrent = check
	if err != nil {
		return attempt, err
	}
	return loop.prepare(ctx, attempt)
}

func (loop *issueLoop) prepare(ctx context.Context, attempt *workerapi.TaskAttempt) (*workerapi.TaskAttempt, error) {
	// Inspect an uncertain external publication before considering new work.
	if attempt.HasPublication() {
		return attempt, nil
	}
	if err := attempt.CheckCurrent(ctx); err != nil {
		var reportErr error
		var blocked *githubapi.IssueBlocked
		var ineligible *githubapi.IssueIneligible
		var conflict *githubapi.PublicationConflict
		var parent *githubapi.IssueParentSpec
		if errors.As(err, &blocked) {
			_, reportErr = attempt.Wait(ctx, blocked.Error(), time.Now().Add(time.Minute))
		} else if errors.As(err, &parent) {
			// Removing the label wakes the issue earlier through its event hint.
			_, reportErr = attempt.Wait(ctx, parent.Error(), time.Now().Add(parentSpecRecheck))
		} else if errors.As(err, &conflict) {
			// A conflicting branch or PR blocks only its issue until a human acts.
			_, reportErr = attempt.Wait(ctx, conflict.Error(), time.Now().Add(time.Minute))
		} else if errors.As(err, &ineligible) {
			reportErr = attempt.Ineligible(ctx, ineligible.Error())
		} else {
			_, reportErr = attempt.Wait(ctx, "Issue observation failed; retrying current repository state", observationRetry(err))
		}
		if reportErr != nil {
			loop.pending = attempt
			return nil, reportErr
		}
		if blocked == nil && ineligible == nil && conflict == nil && parent == nil {
			return nil, err
		}
		return nil, nil
	}
	return attempt, nil
}

// parentSpecRecheck bounds how long a skipped parent spec goes unobserved when
// no repository hint arrives for it.
const parentSpecRecheck = 15 * time.Minute

func (loop *issueLoop) inventory(ctx context.Context, control *workerv1.TaskControl, refresh bool) error {
	if refresh && control.DevelopmentMode == "automatic" {
		candidates, err := loop.provider.DiscoverIssues(ctx, loop.repository)
		if err != nil {
			return err
		}
		loop.candidates = candidates
		loop.nextObservation = time.Now().Add(time.Minute)
	}
	return nil
}

// unsupportedBlockersWarning names markdown "Blocked by" references that are
// not honoured as prerequisites, so authors can see why work started anyway.
func unsupportedBlockersWarning(numbers []int64) string {
	if len(numbers) == 0 {
		return ""
	}
	references := make([]string, len(numbers))
	for i, number := range numbers {
		references[i] = fmt.Sprintf("#%d", number)
	}
	return fmt.Sprintf("Warning: the issue's Blocked by section references %s, which are not prerequisites; only native GitHub issue dependencies and \"Depends on: issue:N\" lines are honoured", strings.Join(references, ", "))
}

// prerequisiteWarning journals against the attempt without changing its
// displayed state; the scheduler still owns task state transitions.
func prerequisiteWarning(engine *localengine.Engine) func(*workerapi.TaskAttempt, string) {
	return func(attempt *workerapi.TaskAttempt, message string) {
		target := attempt.Target()
		_ = engine.Emit(localengine.Event{Kind: localengine.Control, TaskID: attempt.ID(), State: "prerequisite_warning", Source: localengine.WorkerOutput, Message: message,
			Details: &localengine.TaskDetails{ResourceKind: target.Kind, ResourceNumber: *target.Number, Resource: fmt.Sprintf("issue #%d", *target.Number)}})
	}
}

// intakeNotice journals when max_open_pull_requests holds or releases new work.
func intakeNotice(engine *localengine.Engine) func(bool, int, int) {
	return func(held bool, open, limit int) {
		state, message := "intake_resumed", fmt.Sprintf("Open pull requests below max_open_pull_requests (%d of %d); taking new issues again", open, limit)
		if held {
			state, message = "intake_held", fmt.Sprintf("%d of %d allowed Dirigent pull requests await merge; new issues wait until one is merged or closed", open, limit)
		}
		_ = engine.Emit(localengine.Event{Kind: localengine.Control, State: state, Source: localengine.WorkerOutput, Message: message})
	}
}
