package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// publicationSettleDelay holds back the first care pass of a PR this worker
// published. GitHub keeps applying labels, mergeability and check suites for a
// short while after creation; observing earlier records a baseline that moves
// before revalidation.
const publicationSettleDelay = time.Minute

// publicationSettlingReason is the informational wait recorded when a freshly
// published PR still changed during its first pass.
const publicationSettlingReason = "GitHub was still settling the freshly published PR; observing it again now"

// Rails returns policy and history; this loop alone chooses due watched PRs.
// Rotation is intentionally basic. Each waiting PR releases the serial slot.
type careLoop struct {
	observer        *githubapi.Observer
	prerequisites   *githubapi.IssueProvider
	repository      string
	nextObservation time.Time
	pending         *workerapi.TaskAttempt
	observeNow      atomic.Bool
	candidates      []githubapi.CareCandidate
	eligibilityAt   map[int64]time.Time
}

func (loop *careLoop) Wake() { loop.observeNow.Store(true) }

// Pending reports a started attempt whose latest report is unacknowledged.
func (loop *careLoop) Pending() bool { return loop.pending != nil }
func (loop *careLoop) Next(ctx context.Context, session *workerapi.Session) (*workerapi.TaskAttempt, error) {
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
		return attempt, nil
	}
	refresh := loop.observeNow.Swap(false) || !time.Now().Before(loop.nextObservation)
	control, err := session.TaskControl(ctx)
	if err != nil {
		return nil, err
	}
	if control.Repository != loop.repository {
		return nil, errors.New("care repository policy changed")
	}
	if err := loop.inventory(ctx, refresh); err != nil {
		return nil, err
	}
	candidates := append([]githubapi.CareCandidate{}, loop.candidates...)
	states := map[int64]*workerv1.WorkerTaskState{}
	publications := map[int64]*workerv1.WorkerTaskState{}
	for i := range control.Tasks {
		state := &control.Tasks[i]
		if state.ResourceKind == "pull_request" {
			states[state.Number] = state
		}
		if state.ResourceKind == "issue" && state.Publication != nil && state.Publication.State == "published" && state.Publication.PullRequestNumber != nil {
			publications[*state.Publication.PullRequestNumber] = state
		}
	}
	seen := map[int64]bool{}
	for _, candidate := range candidates {
		seen[candidate.Number] = true
	}
	if control.Events != nil {
		for _, hint := range *control.Events {
			if hint.ResourceKind == "pull_request" && hint.Number != nil && !seen[*hint.Number] {
				candidates = append(candidates, githubapi.CareCandidate{Number: *hint.Number})
				seen[*hint.Number] = true
			}
		}
	}
	// A new durable publication enters care immediately between inventories.
	for number := range publications {
		state := states[number]
		if !seen[number] && (state == nil || state.Selected == nil || *state.Selected) {
			candidates = append(candidates, githubapi.CareCandidate{Number: number})
			seen[number] = true
		}
	}
	// Previously watched PRs must be settled when closed or unselected offline.
	for number, state := range states {
		if !seen[number] && (state.Status != "completed" || state.Selected == nil || *state.Selected) {
			candidates = append(candidates, githubapi.CareCandidate{Number: number})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := states[candidates[i].Number], states[candidates[j].Number]
		if (a != nil && a.RequestId != nil) != (b != nil && b.RequestId != nil) {
			return a != nil && a.RequestId != nil
		}
		ai, bi := a != nil && a.Status == "interrupted", b != nil && b.Status == "interrupted"
		if ai != bi {
			return ai
		}
		var at, bt time.Time
		if a != nil && a.LastAttemptAt != nil {
			at = *a.LastAttemptAt
		}
		if b != nil && b.LastAttemptAt != nil {
			bt = *b.LastAttemptAt
		}
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return candidates[i].Number < candidates[j].Number
	})
	for _, candidate := range candidates {
		previous := states[candidate.Number]
		hint := resourceHint(control, "pull_request", candidate.Number)
		// Inventory also reveals a pushed head when its webhook hint was lost.
		moved := candidate.Head != "" && previous != nil && previous.ObservedHead != nil && *previous.ObservedHead != candidate.Head
		due := taskDue(previous, hint, moved)
		if loop.eligibilityAt == nil {
			loop.eligibilityAt = map[int64]time.Time{}
		}
		if !due && hint == nil && !moved && time.Now().Before(loop.eligibilityAt[candidate.Number]) {
			continue
		}
		target := workerapi.ResourceTarget{Kind: "pull_request", Number: &candidate.Number, Repository: loop.repository, DefaultBranch: control.DefaultBranch}
		current, err := loop.observer.CareCandidate(ctx, target)
		if err != nil {
			return nil, err
		}
		if !current.Selected(control.CarePolicy) {
			for i, cached := range loop.candidates {
				if cached.Number == candidate.Number {
					loop.candidates = append(loop.candidates[:i], loop.candidates[i+1:]...)
					break
				}
			}
			if previous == nil || previous.Selected != nil && !*previous.Selected || attemptLimited(previous) {
				if err := consumeHint(ctx, session, control, "pull_request", candidate.Number); err != nil {
					return nil, err
				}
				continue
			}
			attempt, err := session.StartTask(ctx, target, control, previous)
			if err != nil {
				if attemptLimitRefused(err) {
					continue
				}
				loop.pending = attempt
				return nil, err
			}
			if err := attempt.Ineligible(ctx, "Automatic care stopped: PR closed, merged, unwatched or excluded"); err != nil {
				loop.pending = attempt
				return nil, err
			}
			continue
		}
		publication := publications[current.Number]
		owned := publication != nil && publication.Publication.Branch == current.Branch
		settling := owned && previous == nil
		if settling && time.Since(current.CreatedAt) < publicationSettleDelay {
			continue
		}
		loop.eligibilityAt[candidate.Number] = time.Now().Add(time.Minute)
		// Cached inventory can lag a head a fresh pass already observed.
		for i := range loop.candidates {
			if loop.candidates[i].Number == candidate.Number {
				loop.candidates[i].Head = current.Head
			}
		}
		if moved {
			moved = current.Head != *previous.ObservedHead
			due = taskDue(previous, hint, moved)
		}
		if !due {
			if err := consumeHint(ctx, session, control, "pull_request", candidate.Number); err != nil {
				return nil, err
			}
			continue
		}
		target.ObservedBaseline, target.BaseRef, target.BaseSHA = current.Baseline, current.BaseRef, current.BaseSHA
		if owned {
			target.PublicationBranch = current.Branch
			target.OriginatingIssueNumber = &publication.Number
		}
		if control.DevelopmentMode == "automatic" && strings.EqualFold(current.HeadRepository, loop.repository) && current.Branch != control.DefaultBranch {
			target.WatchedBranch = current.Branch
		}
		p := control.CarePolicy.BranchUpdate
		branch := controlroot.BranchUpdatePolicy{Strategy: string(p.Strategy), Conflicts: string(p.Conflicts), MaxAttempts: p.MaxAttempts, TimeoutSeconds: p.TimeoutSeconds, OwnedPullRequests: p.OwnedPullRequests}
		target.BranchUpdatePolicy = branch.Fingerprint()
		target.BranchOwned = target.CareBranch() != "" || slices.Contains(p.OwnedPullRequests, current.Number)
		kind := "update_pull_request"
		if p.Strategy == "rebase" {
			kind = "rebase_pull_request"
		}
		target.BranchUpdateAllowed = slices.Contains(control.CarePolicy.AllowedKinds, kind)
		attempt, err := session.StartTask(ctx, target, control, previous)
		if attempt == nil {
			if attemptLimitRefused(err) {
				continue
			}
			return nil, err
		}
		attempt.SettlingPublication = settling
		attempt.CheckCurrent = func(ctx context.Context) error {
			policy, err := session.TaskControl(ctx)
			if err != nil {
				return err
			}
			if policy.DefaultBranch != control.DefaultBranch || policy.DevelopmentMode != control.DevelopmentMode || !reflect.DeepEqual(policy.CarePolicy, control.CarePolicy) {
				return workerapi.ErrContractIncompatible
			}
			pr, err := loop.observer.CareCandidate(ctx, target)
			if err != nil {
				return err
			}
			if !pr.Selected(policy.CarePolicy) || pr.Branch != current.Branch || pr.BaseRef != current.BaseRef || pr.Body != current.Body {
				return githubapi.ErrStaleResource
			}
			central := centralMaintenance(policy.CarePolicy, control.DevelopmentMode == "automatic")
			if control.DevelopmentMode == "automatic" && !central.Authorizes(policy.CarePolicy.PullRequests, pr.Authority(target)) {
				return githubapi.ErrMaintenanceAuthority
			}
			if loop.prerequisites != nil {
				return loop.prerequisites.CheckPrerequisites(ctx, target, pr.Body, policy)
			}
			return nil
		}
		if err != nil {
			loop.pending = attempt
			return nil, err
		}
		if cause := attempt.CheckCurrent(ctx); cause != nil {
			until, reason := observationRetry(cause), "Waiting for PR authority or prerequisites: "+cause.Error()
			if settling && errors.Is(cause, githubapi.ErrStaleResource) {
				until, reason = time.Now(), publicationSettlingReason
			}
			if _, err := attempt.Wait(ctx, reason, until); err != nil {
				loop.pending = attempt
				return nil, err
			}
			var blocked *githubapi.IssueBlocked
			if !errors.As(cause, &blocked) && !errors.Is(cause, githubapi.ErrMaintenanceAuthority) && !errors.Is(cause, githubapi.ErrStaleResource) {
				return nil, cause
			}
			continue
		}
		if err := attempt.ObserveCare(ctx, current.Head, current.Draft); err != nil {
			loop.pending = attempt
			return nil, err
		}
		return attempt, nil
	}
	return nil, nil
}
func centralMaintenance(policy workerv1.CarePolicy, automatic bool) controlroot.MaintenancePolicy {
	return controlroot.MaintenancePolicy{AutomaticOwned: automatic, ShadowEvidenceSHA: policy.ShadowEvidenceSha256, Authors: policy.Authors, Labels: policy.Labels, Branches: policy.Branches, BotLogins: policy.BotLogins}
}

func (loop *careLoop) inventory(ctx context.Context, refresh bool) error {
	if refresh {
		candidates, err := loop.observer.DiscoverPullRequests(ctx, loop.repository)
		if err != nil {
			return err
		}
		loop.candidates = candidates
		loop.nextObservation = time.Now().Add(time.Minute)
	}
	return nil
}
