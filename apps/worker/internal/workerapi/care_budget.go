package workerapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

var ErrCIRetryPending = errors.New("CI retry acceptance is not yet visible; waiting to inspect the workflow run")

type CareBudgetExhausted struct{ Key string }

func (e *CareBudgetExhausted) Error() string {
	return "Care retry budget exhausted for " + e.Key + "; inspect the current failure before requesting more work"
}

// CareWindow is the time limit of the current attempt of a timed care budget.
type CareWindow struct {
	Deadline    time.Time
	Used, Limit int
	// Fresh reports a limit started by this call rather than one recorded by
	// an earlier start.
	Fresh bool
}

// ReserveCareBudget reports consumption before the operation starts. Scratch
// cleanup and fresh task attempts cannot replenish the same head's budget.
func (a *TaskAttempt) ReserveCareBudget(ctx context.Context, key, head string, limit int) error {
	_, err := a.updateCareBudget(ctx, key, head, limit, func(budget *workerv1.CareBudget) error {
		if budget.Used >= min(budget.Limit, limit) {
			return &CareBudgetExhausted{Key: key}
		}
		if budget.Deadline != nil && !time.Now().Before(*budget.Deadline) {
			return &CareBudgetExhausted{Key: key + " (time limit)"}
		}
		budget.Used++
		return nil
	})
	return err
}

// CareDeadline returns the time limit for work that runs before a timed care
// attempt is reserved. A running limit recorded by an earlier start is kept, so
// a restarted attempt continues against its own deadline. Otherwise a fresh
// limit starts now, unless every attempt is spent and the last one has ended.
func (a *TaskAttempt) CareDeadline(ctx context.Context, key, head string, limit int, timeout time.Duration) (CareWindow, error) {
	if timeout <= 0 {
		return CareWindow{}, errors.New("invalid care time limit")
	}
	fresh := false
	budget, err := a.updateCareBudget(ctx, key, head, limit, func(budget *workerv1.CareBudget) error {
		now := time.Now()
		if budget.Deadline != nil && now.Before(*budget.Deadline) {
			return nil
		}
		if budget.Deadline != nil && budget.Used >= min(budget.Limit, limit) {
			return &CareBudgetExhausted{Key: key + " (time limit)"}
		}
		deadline := now.Add(timeout)
		budget.Deadline, fresh = &deadline, true
		return nil
	})
	if err != nil {
		return CareWindow{}, err
	}
	return CareWindow{Deadline: *budget.Deadline, Used: budget.Used, Limit: budget.Limit, Fresh: fresh}, nil
}

// ReserveCareAttempt spends one timed attempt before it starts and gives it its
// own time limit. A zero timeout keeps the current limit, for the first attempt
// of a pass whose limit CareDeadline has just started.
func (a *TaskAttempt) ReserveCareAttempt(ctx context.Context, key, head string, limit int, timeout time.Duration) (CareWindow, error) {
	if timeout < 0 {
		return CareWindow{}, errors.New("invalid care time limit")
	}
	budget, err := a.updateCareBudget(ctx, key, head, limit, func(budget *workerv1.CareBudget) error {
		if budget.Used >= min(budget.Limit, limit) {
			return &CareBudgetExhausted{Key: key}
		}
		if timeout == 0 && budget.Deadline == nil {
			return errors.New("care attempt has no time limit")
		}
		budget.Used++
		if timeout > 0 {
			deadline := time.Now().Add(timeout)
			budget.Deadline = &deadline
		}
		return nil
	})
	if err != nil {
		return CareWindow{}, err
	}
	return CareWindow{Deadline: *budget.Deadline, Used: budget.Used, Limit: budget.Limit}, nil
}

// PreviousEvidence returns the evidence the task's previous report recorded
// under a reference prefix, such as the stops of earlier care attempts.
func (a *TaskAttempt) PreviousEvidence(prefix string) []Evidence {
	a.mu.Lock()
	defer a.mu.Unlock()
	evidence := []Evidence{}
	if a.previousOutcome == nil || prefix == "" {
		return evidence
	}
	for _, item := range a.previousOutcome.Evidence {
		if item.Reference != nil && strings.HasPrefix(*item.Reference, prefix) {
			evidence = append(evidence, Evidence{Kind: EvidenceKind(item.Kind), Result: EvidenceResult(item.Result), Summary: item.Summary, Reference: *item.Reference})
		}
	}
	return evidence
}

// PreviousMergeReadiness returns the merge readiness the task's previous report
// announced, if any.
func (a *TaskAttempt) PreviousMergeReadiness() *MergeReadiness {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.previousOutcome == nil || a.previousOutcome.MergeReadiness == nil {
		return nil
	}
	previous := a.previousOutcome.MergeReadiness
	readiness := &MergeReadiness{
		Decision:             MergeReadinessDecision(previous.Decision),
		HeadSHA:              previous.HeadSha,
		WorkflowFingerprint:  previous.WorkflowFingerprint,
		EvidenceVersion:      previous.EvidenceVersion,
		PullRequest:          MergeReadyPullRequest{Number: previous.PullRequest.Number, Title: previous.PullRequest.Title, URL: previous.PullRequest.Url},
		ChecksSummary:        previous.ChecksSummary,
		ReviewEvidence:       previous.ReviewEvidence,
		ResolvedSpecEvidence: append([]string{}, previous.ResolvedSpecEvidence...),
	}
	if previous.Mention != nil {
		readiness.Mention = *previous.Mention
	}
	if previous.RiskTier != nil {
		readiness.RiskTier = riskTierFromReport(*previous.RiskTier)
	}
	return readiness
}

// CareBudgetCheckpoint captures one budget before it is reserved. The returned
// restore reports the captured state again, so an operation that could not run
// because its provider is unavailable spends no attempt and starts no deadline.
func (a *TaskAttempt) CareBudgetCheckpoint(key, head string) func(context.Context) error {
	match := func(b workerv1.CareBudget) bool { return b.Key == key && b.HeadSha == head }
	a.mu.Lock()
	var previous *workerv1.CareBudget
	if a.report.CareBudgets != nil {
		if index := slices.IndexFunc(*a.report.CareBudgets, match); index >= 0 {
			budget := (*a.report.CareBudgets)[index]
			previous = &budget
		}
	}
	a.mu.Unlock()
	return func(ctx context.Context) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		budgets := []workerv1.CareBudget{}
		if a.report.CareBudgets != nil {
			budgets = slices.Clone(*a.report.CareBudgets)
		}
		index := slices.IndexFunc(budgets, match)
		switch {
		case index < 0 && previous == nil:
			return nil
		case previous == nil:
			budgets = slices.Delete(budgets, index, index+1)
		case index < 0:
			budgets = append(budgets, *previous)
		default:
			budgets[index] = *previous
		}
		a.report.CareBudgets = &budgets
		a.report.Summary = "Care budget for " + key + " unchanged while the provider is unavailable"
		a.report.Sequence++
		return a.send(ctx)
	}
}

// updateCareBudget applies change to one budget, creating it when absent, and
// reports the result before the caller starts the budgeted work.
func (a *TaskAttempt) updateCareBudget(ctx context.Context, key, head string, limit int, change func(*workerv1.CareBudget) error) (workerv1.CareBudget, error) {
	if key == "" || len(key) > 160 || limit < 1 || limit > 10 {
		return workerv1.CareBudget{}, errors.New("invalid care retry budget")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	budgets := []workerv1.CareBudget{}
	if a.report.CareBudgets != nil {
		budgets = slices.Clone(*a.report.CareBudgets)
	}
	index := slices.IndexFunc(budgets, func(b workerv1.CareBudget) bool { return b.Key == key && b.HeadSha == head })
	if index < 0 {
		if len(budgets) >= 16 {
			return workerv1.CareBudget{}, &CareBudgetExhausted{Key: "current PR head"}
		}
		budgets = append(budgets, workerv1.CareBudget{Key: key, HeadSha: head, Limit: limit})
		index = len(budgets) - 1
	}
	if err := change(&budgets[index]); err != nil {
		return workerv1.CareBudget{}, err
	}
	budget := budgets[index]
	a.report.CareBudgets = &budgets
	a.report.Summary = fmt.Sprintf("Care attempt %d/%d for %s", budget.Used, budget.Limit, key)
	a.report.Sequence++
	return budget, a.send(ctx)
}
