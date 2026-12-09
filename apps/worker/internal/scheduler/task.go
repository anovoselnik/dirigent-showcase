package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// ExecutionFailure carries the coordinator's classified retry policy across
// the executor boundary; generic provider failures remain retryable by Rails.
type ExecutionFailure struct {
	Failure workerapi.Failure
	Cause   error
	// AvailableAt marks an availability wait, such as a provider usage limit:
	// the task waits until then without spending its retry budget.
	AvailableAt time.Time
	// Reobserve marks facts that were still settling, such as a freshly
	// published PR: the attempt records an informational wait due immediately
	// instead of a failure, and the next pass observes the settled state.
	Reobserve bool
	// Unauthenticated names a provider whose login expired or is missing. That
	// pauses every new provider turn on this worker, not only this task.
	Unauthenticated string
}

func (e *ExecutionFailure) Error() string { return e.Failure.Message }
func (e *ExecutionFailure) Unwrap() error { return e.Cause }

func (s *Scheduler) execute(ctx context.Context, active *task) {
	defer func() {
		active.cancel()
		s.mu.Lock()
		delete(s.tasks, active.claim.ID())
		s.mu.Unlock()
		close(active.done)
		s.notify()
	}()
	heartbeatCtx, heartbeatCancel := context.WithCancel(ctx)
	defer heartbeatCancel()
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				requestCtx, cancel := context.WithTimeout(heartbeatCtx, s.options.RequestBudget)
				err := active.claim.Heartbeat(requestCtx)
				cancel()
				if err != nil {
					if !active.claim.Revoked(err) {
						continue
					}
					active.cancel()
					return
				}
			}
		}
	}()
	var result Result
	var err error
	if active.claim.Target().Kind == "issue" {
		result, err = s.options.ExecuteIssue(ctx, active.claim)
	} else {
		result, err = s.options.Execute(ctx, active.claim)
	}
	// Provider validation can require several GitHub reads. Keep renewal and
	// cancellation live until it finishes; reserve the short report deadline for
	// the coordinator write itself.
	var fresh *workerapi.FreshTask
	var validationErr error
	if err == nil {
		validationCtx, validationCancel := context.WithTimeout(ctx, 30*time.Second)
		fresh, validationErr = active.claim.Revalidate(validationCtx, result.Revalidator)
		validationCancel()
	}
	heartbeatCancel()
	<-heartbeatDone
	active.finalizing.Lock()
	cancelled := active.operatorCancelled
	active.finalizing.Unlock()
	if cancelled {
		return
	}
	state := "completed"
	message := result.Outcome.Summary
	if ctx.Err() != nil {
		{
			issue := active.claim
			reportCtx, cancel := context.WithTimeout(s.options.Engine.ExecutionContext(context.Background()), time.Second)
			defer cancel()
			if reportCtx.Err() == nil {
				if err := issue.Interrupt(reportCtx); err != nil {
					// A policy-triggered interruption can leave the scheduler live.
					// Drain the run so its durable attempt always reaches release
					// recovery before another attempt may start.
					s.mu.Lock()
					s.draining = true
					s.mu.Unlock()
				}
			}
			// A stopped run's durable running attempt is interrupted when its
			// recorded ownership is released, including release on next startup.
		}
		active.finalizing.Lock()
		if !active.operatorCancelled {
			_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: active.claim.ID(), State: "suspended", Message: "Execution interrupted; owned processes stopped; task retries from current facts on start"})
		}
		active.finalizing.Unlock()
		return
	}
	// Reports retain the serial slot and exact ordered payload until acknowledgment or stop.
	reportCtx := ctx
	failure := workerapi.Failure{Category: workerapi.FailureProvider, Code: "execution_failed", Message: "Task execution failed", Stage: "execution", Verification: "not_run", Action: "Review the local diagnostic cause, correct the failure, and request the task again"}
	localCause := ""
	if err != nil {
		localCause = err.Error()
	}
	var classified *ExecutionFailure
	var availableAt time.Time
	if errors.As(err, &classified) {
		failure = classified.Failure
		availableAt = classified.AvailableAt
		if classified.Cause != nil {
			localCause = classified.Cause.Error()
		}
		if classified.Unauthenticated != "" {
			s.authenticationFailed(classified.Unauthenticated)
		}
	}
	if settling := reobservation(err, validationErr); settling != nil {
		err = nil
		if _, err = active.claim.Wait(reportCtx, settling.Failure.Message, time.Now()); err != nil {
			state = "suspended"
			message = "Coordinator wait was not confirmed"
		} else {
			state = "waiting"
			message = settling.Failure.Message
		}
	} else if err == nil {
		if validationErr != nil {
			err = validationErr
			localCause = validationErr.Error()
			failure = workerapi.Failure{Category: workerapi.FailureProvider, Code: "final_revalidation_failed", Message: "Final resource revalidation failed", Stage: "final_revalidation", Verification: result.Verification, Action: "Refresh the resource state, resolve the reported provider or baseline problem, and reconcile again"}
			if errors.As(validationErr, &classified) {
				failure = classified.Failure
				availableAt = classified.AvailableAt
				failure.Stage = "final_revalidation"
				failure.Verification = result.Verification
				if classified.Cause != nil {
					localCause = classified.Cause.Error()
				}
			}
		} else if !result.WaitUntil.IsZero() {
			if active.claim.Target().Kind == "pull_request" {
				_, err = fresh.Wait(reportCtx, result.WaitReason, result.WaitUntil, result.Outcome)
			} else {
				// The v1 wait outcome is a PR observation. Issue dependencies use
				// the existing bounded reason-only wait after resource validation.
				_, err = active.claim.Wait(reportCtx, result.WaitReason, result.WaitUntil)
			}
			if err != nil {
				state = "suspended"
				message = "Coordinator wait was not confirmed"
			} else {
				state = "waiting"
				message = result.WaitReason
			}
		} else if err = fresh.Complete(reportCtx, result.Outcome); err != nil {
			// A lost response may already have committed. Do not turn an uncertain
			// completion into a different durable outcome.
			state = "suspended"
			message = "Coordinator completion was not confirmed"
		}
	}
	if err != nil && state != "suspended" {
		if failure.Stage == "" {
			failure.Stage = "execution"
		}
		if failure.Verification == "" {
			failure.Verification = "not_run"
		}
		if failure.Action == "" {
			failure.Action = "Review the local diagnostic cause, correct the failure, and reconcile again"
		}
		failure.Message = boundedRedacted(s.options.Engine.Redact(failure.Message), 1000)
		failure.Action = boundedRedacted(s.options.Engine.Redact(failure.Action), 500)
		state = "failed"
		message = failure.Message
		var disposition *workerapi.Disposition
		var reportErr error
		if availableAt.IsZero() {
			disposition, reportErr = active.claim.Fail(ctx, failure)
		} else {
			disposition, reportErr = active.claim.Unavailable(ctx, failure, availableAt)
		}
		if reportErr != nil {
			state = "suspended"
		} else if disposition.Status == "waiting" {
			state = "waiting"
			if disposition.WaitingReason != nil {
				message = *disposition.WaitingReason
			}
		}
	}
	stage := ""
	if result.Outcome.Care != nil {
		switch result.Outcome.Care.Outcome {
		case "ready":
			stage = "waiting_for_review"
		case "needs_human", "blocked":
			stage = "needs_input"
		}
	}
	if result.Outcome.BranchUpdate != nil && result.Outcome.BranchUpdate.Stage == "needs_human" {
		stage = "needs_input"
	}
	if result.Outcome.Handoff != nil && result.Outcome.Handoff.UnresolvedAction != "" {
		stage = "needs_input"
	}
	if state == "waiting" {
		stage = "waiting"
		if result.Outcome.PullRequestObservation != nil && result.Outcome.PullRequestObservation.Checks.Pending > 0 {
			stage = "waiting_for_ci"
		}
		if result.Outcome.MergeReadiness != nil && result.Outcome.MergeReadiness.Decision == workerapi.MergeReady {
			stage = "ready_for_merge"
		}
	}
	for _, evidence := range result.Outcome.Evidence {
		if evidence.Kind == workerapi.EvidenceTest && evidence.Result == workerapi.EvidenceFailed {
			stage = "verification_failed"
		}
	}
	details := &localengine.TaskDetails{Outcome: message, Handoff: handoff(result)}
	if err != nil {
		details.FailureCode, details.FailureStage, details.FailureCause = failure.Code, failure.Stage, localCause
		details.Handoff = failure.Action
		stage = failure.Stage
		if failure.Verification == "failed" {
			stage = "verification_failed"
		}
		if failure.Category == workerapi.FailureNeedsHuman && failure.Verification != "failed" {
			stage = "needs_input"
		}
		if !availableAt.IsZero() {
			stage = "waiting"
			details.NextCheck = availableAt.UTC().Format(time.RFC3339)
		}
	}
	active.finalizing.Lock()
	defer active.finalizing.Unlock()
	if !active.operatorCancelled {
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: active.claim.ID(), State: state, Stage: stage, Details: details, Message: message})
	}
}

// reobservation returns the settling failure of an execution or, after a
// successful execution, of its final revalidation.
func reobservation(err, validationErr error) *ExecutionFailure {
	if err == nil {
		err = validationErr
	}
	var settling *ExecutionFailure
	if errors.As(err, &settling) && settling.Reobserve {
		return settling
	}
	return nil
}

func boundedRedacted(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit-1]) + "…"
}
func handoff(result Result) string {
	if result.Outcome.Handoff != nil {
		return result.Outcome.Handoff.Summary
	}
	return ""
}

func (s *Scheduler) cancelTask(active *task) error {
	active.finalizing.Lock()
	defer active.finalizing.Unlock()
	if active.operatorCancelled {
		return nil
	}
	intent := active.claim.CancellationIntent()
	s.mu.Lock()
	s.pending[active.claim.ID()] = intent
	persistErr := s.persistCancellations()
	s.mu.Unlock()
	active.operatorCancelled = true
	active.cancel()
	_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Cancellation, TaskID: active.claim.ID(), State: "cancellation_pending", Message: "Local cancellation requested; awaiting Rails confirmation"})
	s.notify()
	if persistErr != nil {
		return persistErr
	}
	return s.retryCancellation(intent)
}

// Project durable attempts even when this control root has lost its journal.
func (s *Scheduler) projectTasks(session *workerapi.Session) {
	status := session.CoordinatorStatus()
	if status == nil || status.TaskRecords == nil {
		return
	}
	snapshot := s.options.Engine.Snapshot()
	for i := len(*status.TaskRecords) - 1; i >= 0; i-- {
		record := (*status.TaskRecords)[i]
		id := record.AttemptId.String()
		// The journal contains live stages; reporting only supplies durable facts.
		state := string(record.TaskStatus)
		if record.TaskStatus == "deferred" {
			state = "waiting"
		}
		if record.TaskStatus == "interrupted" {
			state = "suspended"
		}
		details := localengine.TaskDetails{DurableTaskID: record.TaskId.String(), AttemptID: record.AttemptId.String(), AttemptOutcome: string(record.Status), ResourceKind: string(record.ResourceKind), RetryBudget: fmt.Sprintf("%d / %d", record.RetryCount, record.RetryLimit)}
		details.Resource = string(record.ResourceKind)
		if record.ResourceNumber != nil {
			details.ResourceNumber = *record.ResourceNumber
			details.Resource = fmt.Sprintf("%s #%d", record.ResourceKind, *record.ResourceNumber)
		}
		if record.Summary != nil {
			details.Outcome = *record.Summary
		}
		if record.FailureCode != nil {
			details.FailureCode = *record.FailureCode
		}
		if record.PullRequestUrl != nil {
			details.PullRequestURL = *record.PullRequestUrl
		}
		if record.NextCheckAt != nil {
			details.NextCheck = record.NextCheckAt.UTC().Format(time.RFC3339)
		}
		stage := ""
		if record.Stage != nil {
			stage = string(*record.Stage)
		}
		current := snapshot.Tasks[id]
		if current.State == state && (stage == "" || current.StageName == stage) && current.AttemptID == details.AttemptID && current.AttemptOutcome == details.AttemptOutcome && current.PullRequestURL == details.PullRequestURL && current.RetryBudget == details.RetryBudget && current.NextCheck == details.NextCheck && current.Outcome == details.Outcome && current.FailureCode == details.FailureCode {
			continue
		}
		s.mu.Lock()
		_, active := s.tasks[id]
		s.mu.Unlock()
		if active {
			// The live journal owns stages for the executing attempt.
			state, stage = current.State, ""
		}
		if !s.projectionChanged(id, projection{State: state, Stage: stage, Details: details}) {
			continue
		}
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: id, State: state, Stage: stage, Details: &details})
	}
}

// projection is the durable record last journaled for an attempt.
type projection struct {
	State   string
	Stage   string
	Details localengine.TaskDetails
}

// projectionChanged records the projection and reports whether it differs
// from the one last journaled for the attempt. A record the display snapshot
// has trimmed is still remembered here, so an unchanged terminal record is
// journaled once rather than on every heartbeat.
func (s *Scheduler) projectionChanged(id string, next projection) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projected == nil {
		s.projected = map[string]projection{}
	}
	if previous, ok := s.projected[id]; ok && previous == next {
		return false
	}
	s.projected[id] = next
	return true
}

// reconcileBlocked retires local blocked entries whose durable task has since
// left the blocked state or no longer exists on the coordinator. The journal
// keeps one entry per attempt, so an old blocked attempt otherwise outlives
// the retry, request or completion that superseded it. It runs on every task
// inventory read, which covers engine startup and `dirigent reconcile`.
func (s *Scheduler) reconcileBlocked(control *workerv1.TaskControl) {
	durable := make(map[string]string, len(control.Tasks))
	for _, task := range control.Tasks {
		durable[task.TaskId.String()] = string(task.Status)
	}
	snapshot := s.options.Engine.Snapshot()
	ids := make([]string, 0)
	for id, task := range snapshot.Tasks {
		if task.State != "blocked" || task.DurableTaskID == "" {
			continue
		}
		if status, ok := durable[task.DurableTaskID]; ok && status == "blocked" {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s.mu.Lock()
		_, active := s.tasks[id]
		s.mu.Unlock()
		if active {
			continue
		}
		message := "Durable task no longer exists on the coordinator"
		if status, ok := durable[snapshot.Tasks[id].DurableTaskID]; ok {
			message = "Durable task is now " + status
		}
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: id, State: "superseded", Message: message})
	}
}
