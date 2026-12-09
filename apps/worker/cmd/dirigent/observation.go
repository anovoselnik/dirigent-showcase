package main

import (
	"context"
	"errors"
	"strings"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func resourceHint(control *workerv1.TaskControl, kind string, number int64) *workerv1.RepositoryEventHint {
	if control.Events != nil {
		for _, event := range *control.Events {
			if string(event.ResourceKind) == kind && event.Number != nil && *event.Number == number {
				return &event
			}
		}
	}
	return nil
}
func consumeHint(ctx context.Context, session *workerapi.Session, control *workerv1.TaskControl, kind string, number int64) error {
	if hint := resourceHint(control, kind, number); hint != nil {
		return session.ConsumeEvents(ctx, []workerv1.RepositoryEventHint{*hint})
	}
	return nil
}

// A hint or observed change wakes an ordinary wait early, but never a
// scheduled failure retry or an exhausted execution budget. A PR parked on a
// human waits only for such a signal or its long safety recheck.
func taskDue(task *workerv1.WorkerTaskState, hint *workerv1.RepositoryEventHint, changed bool) bool {
	if task == nil || task.RequestId != nil {
		return true
	}
	if task.FailureCode != nil && *task.FailureCode == "operator_cancelled" || attemptLimited(task) {
		return false
	}
	if workerapi.AwaitsHuman(task) {
		return hint != nil || changed || task.NextCheckAt == nil || !task.NextCheckAt.After(time.Now())
	}
	if task.RetryCount >= task.RetryLimit {
		return false
	}
	if task.NextCheckAt != nil && task.NextCheckAt.After(time.Now()) {
		return (hint != nil || changed) && task.FailureCode == nil
	}
	return true
}

// attemptLimitRefused reports Rails refusing a new automatic attempt because the
// task just reached its automatic attempt bound. Rails has blocked that task;
// the worker skips it rather than treating the refusal as a coordinator outage.
func attemptLimitRefused(err error) bool {
	var api *workerapi.APIError
	return errors.As(err, &api) && api.Code == "task_report_conflict" && strings.Contains(api.Message, "Automatic attempts stopped")
}

// attemptLimited reports a task Rails stopped at its automatic attempt bound.
// Only an explicit request may start another attempt, including the closing
// attempt that would otherwise record an ineligible resource.
func attemptLimited(task *workerv1.WorkerTaskState) bool {
	return task != nil && task.RequestId == nil && task.FailureCode != nil && *task.FailureCode == "attempt_limit"
}

func observationRetry(cause error) time.Time {
	until := time.Now().Add(time.Minute)
	var provider interface{ RetryAt() time.Time }
	if errors.As(cause, &provider) && provider.RetryAt().After(until) {
		until = provider.RetryAt()
	}
	return until
}

func observationUnavailable(err error) bool {
	var reset interface{ RetryAt() time.Time }
	var transient interface{ Temporary() bool }
	var http *githubapi.HTTPFailure
	var api *workerapi.APIError
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &reset) || errors.As(err, &transient) && transient.Temporary() || errors.As(err, &http) && http.Transient || errors.As(err, &api) && api.Retryable
}
