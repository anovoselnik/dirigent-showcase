// Package scheduler owns the single project task slot and its lifetime.
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

const (
	// HeartbeatInterval is the idle coordinator heartbeat and claim cadence.
	// ADR 0007 polls the coordinator in seconds, never sub-second. Rails shows a
	// worker connected for two minutes after its last heartbeat, so this leaves
	// several beats of margin while remote hints wait at most one interval.
	// Local task, pause and control changes wake the scheduler early.
	HeartbeatInterval = 15 * time.Second
	// localChangeInterval compares local heartbeat state without network traffic.
	localChangeInterval = time.Second
	// CoordinatorRequestBudget bounds one poll's session and heartbeat requests
	// and leaves time to retry a stalled request on a fresh connection.
	CoordinatorRequestBudget = 10 * time.Second
)

type Result struct {
	WaitUntil    time.Time
	WaitReason   string
	Outcome      workerapi.Outcome
	Revalidator  workerapi.Revalidator
	Verification string
}
type Options struct {
	DevelopmentMode  string
	Publication      workerv1.ProjectPublicationPolicy
	ExecutionBlocker func() string
	// Providers describes the provider installations turns resolve to.
	Providers  func() string
	Degraded   func() string
	Engine     *localengine.Engine
	Client     *workerapi.Client
	Session    workerapi.SessionOptions
	Repository string
	Execute    func(context.Context, *workerapi.TaskAttempt) (Result, error)
	WakeIssues func()
	WakeCare   func()
	Observe    func(context.Context, *workerapi.Session, *workerv1.TaskControl) error
	NextCare   func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error)
	NextIssue  func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error)
	// CarePending and IssuePending report a selector holding a report the
	// coordinator has not acknowledged for an attempt it already started.
	CarePending  func() bool
	IssuePending func() bool
	ExecuteIssue func(context.Context, *workerapi.TaskAttempt) (Result, error)
	// PollInterval is the claim/heartbeat cadence, HeartbeatInterval unless a
	// test shortens it; Rails retains waiting/backoff.
	PollInterval time.Duration
	// RequestBudget bounds coordinator liveness requests, CoordinatorRequestBudget
	// unless a test shortens it.
	RequestBudget time.Duration
	// ProbeAuthentication checks a provider login after a turn failed as
	// unauthenticated; new tasks start only once it succeeds.
	ProbeAuthentication func(ctx context.Context, provider string) error
	// AuthenticationRetry is the first probe backoff, AuthenticationRetry unless
	// a test shortens it.
	AuthenticationRetry time.Duration
}
type Scheduler struct {
	updateStatus  func() string
	recoveryLocks sync.Map
	pending       map[string]workerapi.CancellationIntent
	options       Options
	mu            sync.Mutex
	session       *workerapi.Session
	tasks         map[string]*task
	draining      bool
	claiming      bool
	pollDone      chan struct{}
	wake          chan struct{}
	lastIssue     bool
	retryAt       time.Time
	failureCount  int
	lastError     error
	// reported is the heartbeat state Rails last accepted, and recoverAt the end
	// of the current backoff; both are guarded by mu so Run can wake early.
	reported  string
	recoverAt time.Time
	// projected remembers the last durable record emitted per attempt so
	// unchanged records are not re-journaled when the display snapshot has
	// trimmed them; the snapshot retains only a bounded number of tasks.
	projected map[string]projection
	// authentication is the current provider login outage, guarded by mu.
	authentication *authenticationOutage
}
type task struct {
	claim             *workerapi.TaskAttempt
	cancel            context.CancelFunc
	done              chan struct{}
	finalizing        sync.Mutex
	operatorCancelled bool
}

func New(options Options) (*Scheduler, error) {
	if options.Engine == nil || options.Client == nil || !options.Publication.Readiness.Valid() {
		return nil, errors.New("scheduler requires engine, coordinator, current publication policy")
	}
	if options.PollInterval <= 0 {
		options.PollInterval = HeartbeatInterval
	}
	if options.RequestBudget <= 0 {
		options.RequestBudget = CoordinatorRequestBudget
	}
	if options.AuthenticationRetry <= 0 {
		options.AuthenticationRetry = AuthenticationRetry
	}
	options.Session.Execution = options.Engine.ExecutionIdentity()
	s := &Scheduler{options: options, tasks: map[string]*task{}, wake: make(chan struct{}, 1), pending: map[string]workerapi.CancellationIntent{}}
	recovery, err := options.Engine.CancellationRecovery()
	if err != nil {
		return nil, err
	}
	if len(recovery) > 0 {
		if err := json.Unmarshal(recovery, &s.pending); err != nil {
			return nil, errors.New("invalid cancellation recovery; preserve state/cancellations.json and repair it before starting")
		}
		if s.pending == nil {
			s.pending = map[string]workerapi.CancellationIntent{}
		}
		for id, intent := range s.pending {
			if id != intent.RequestID.String() || intent.ProjectID != options.Session.ProjectID || intent.Target.Repository != options.Repository {
				return nil, errors.New("cancellation recovery does not match this repository/project")
			}
			_ = options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: id, State: "cancellation_pending", Details: &localengine.TaskDetails{Resource: resourceLabel(intent.Target), ResourceKind: intent.Target.Kind, ResourceNumber: resourceNumber(intent.Target)}})
		}
	}
	options.Engine.SetController(s)
	return s, nil
}
func (s *Scheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run drains on engine shutdown signals; TUI contexts never reach this method.
func (s *Scheduler) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.options.PollInterval)
	defer ticker.Stop()
	local := time.NewTicker(min(s.options.PollInterval, localChangeInterval))
	defer local.Stop()
	stopping := ctx.Done()
	due := true
	for {
		s.mu.Lock()
		drained := s.draining && len(s.tasks) == 0 && len(s.pending) == 0 && !s.claiming
		s.mu.Unlock()
		if drained {
			s.release()
			return s.options.Engine.Close()
		}
		// Network polling is asynchronous so it cannot delay operator cancellation.
		s.mu.Lock()
		if due && !s.claiming && (!s.draining || len(s.pending) > 0) {
			due = false
			s.claiming = true
			s.pollDone = make(chan struct{})
			go s.poll()
		}
		s.mu.Unlock()
		select {
		case <-stopping:
			s.mu.Lock()
			s.draining = true
			for _, active := range s.tasks {
				active.cancel()
			}
			s.mu.Unlock()
			_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "draining", Message: "Stopping execution; interrupted tasks will retry fresh"})
			stopping = nil
			due = true
		case <-s.options.Engine.Done():
			// Forced service teardown must not leave owned execution or polling behind.
			s.mu.Lock()
			s.draining = true
			pending, claiming := s.pollDone, s.claiming
			s.mu.Unlock()
			if claiming {
				<-pending
			}
			s.mu.Lock()
			active := make([]*task, 0, len(s.tasks))
			for _, task := range s.tasks {
				task.cancel()
				active = append(active, task)
			}
			s.mu.Unlock()
			for _, task := range active {
				<-task.done
			}
			s.release()
			return nil
		case <-ticker.C:
			due = true
		case <-s.wake:
			due = true
		case <-local.C:
			// An in-flight poll is about to report current state itself.
			s.mu.Lock()
			claiming := s.claiming
			s.mu.Unlock()
			due = due || !claiming && s.localChange()
		}
	}
}

// localChange reports heartbeat state Rails has not yet seen, or an elapsed
// backoff, without network traffic; unchanged idle state waits for the ticker.
func (s *Scheduler) localChange() bool {
	s.mu.Lock()
	recovering := !s.recoverAt.IsZero() && !time.Now().Before(s.recoverAt)
	reported := s.reported
	s.mu.Unlock()
	if recovering {
		return true
	}
	if reported == "" {
		return false
	}
	state, tasks, blocker := s.heartbeatState()
	return heartbeatSignature(state, tasks, blocker) != reported
}

// heartbeatState is the exact local payload a heartbeat reports.
func (s *Scheduler) heartbeatState() (workerv1.HealthState, []workerv1.LifecycleTask, string) {
	s.mu.Lock()
	state := workerv1.HealthStateIdle
	if len(s.tasks) > 0 || s.draining || s.options.Engine.Status().Paused || s.options.Execute == nil {
		state = workerv1.HealthStateBusy
	}
	active := len(s.tasks) > 0
	s.mu.Unlock()
	tasks := []workerv1.LifecycleTask{}
	if active {
		snapshot := s.options.Engine.Snapshot()
		s.mu.Lock()
		for id := range s.tasks {
			task := snapshot.Tasks[id]
			tasks = append(tasks, workerv1.LifecycleTask{AttemptId: uuid.MustParse(id), Stage: workerv1.TaskStage(task.LifecycleStage())})
		}
		s.mu.Unlock()
	}
	return state, tasks, s.executionBlocker()
}

func heartbeatSignature(state workerv1.HealthState, tasks []workerv1.LifecycleTask, blocker string) string {
	entries := make([]string, 0, len(tasks))
	for _, task := range tasks {
		entries = append(entries, task.AttemptId.String()+"="+string(task.Stage))
	}
	slices.Sort(entries)
	return string(state) + "|" + blocker + "|" + strings.Join(entries, ",")
}

func (s *Scheduler) poll() {
	defer func() { s.mu.Lock(); s.claiming = false; close(s.pollDone); s.mu.Unlock() }()
	if time.Now().Before(s.retryAt) {
		s.health(s.lastError)
		return
	}

	if pending, signedOut := s.retryPending(); pending {
		// Confirming the cancellation needs a working login; say so.
		s.health(signedOut)
		return
	}
	s.mu.Lock()
	draining := s.draining
	s.mu.Unlock()
	if draining {
		return
	}
	s.mu.Lock()
	session := s.session
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), s.options.RequestBudget)
	defer cancel()
	var err error
	if session == nil {
		session, err = s.options.Client.OpenSession(ctx, s.options.Session)
		if err == nil && s.options.DevelopmentMode != "" && session.DevelopmentMode() != s.options.DevelopmentMode {
			err = fmt.Errorf("%w: project development policy changed; restart the worker", workerapi.ErrContractIncompatible)
		}
		if err == nil && *session.PublicationPolicy() != s.options.Publication {
			err = fmt.Errorf("%w: project publication policy changed; restart the worker", workerapi.ErrContractIncompatible)
		}
		if err == nil && session.RepositoryFullName() != s.options.Repository {
			err = errors.New("repository binding mismatch")
		}
	}
	reported := ""
	if err == nil {
		state, tasks, blocker := s.heartbeatState()
		reported = heartbeatSignature(state, tasks, blocker)
		executionBlocker := workerv1.HeartbeatRequestExecutionBlocker(blocker)
		err = session.Heartbeat(ctx, state, workerv1.HeartbeatRequest{LifecycleTasks: &tasks, ExecutionBlocker: &executionBlocker})
	}
	if err != nil {
		s.mu.Lock()
		s.session = nil
		s.mu.Unlock()
		s.backoff(err)
		return
	}
	s.mu.Lock()
	s.session = session
	s.reported = reported
	s.recoverAt = time.Time{}
	s.mu.Unlock()
	s.health(nil)
	s.projectTasks(session)
	s.mu.Lock()
	if s.draining || s.options.Engine.Status().Paused || len(s.tasks) >= 1 || len(s.pending) > 0 || s.options.Execute == nil {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if s.authenticationBlocked() {
		return
	}
	taskCtx, taskCancel := context.WithTimeout(context.Background(), 30*time.Second)
	var claim *workerapi.TaskAttempt
	selectCare := func() {
		if s.options.NextCare != nil {
			claim, err = s.options.NextCare(taskCtx, session)
		}
	}
	careFirst := s.lastIssue
	control, controlErr := session.TaskControl(taskCtx)
	if controlErr != nil {
		err = controlErr
	} else {
		s.reconcileBlocked(control)
		var latest time.Time
		for _, previous := range control.Tasks {
			if previous.LastAttemptAt != nil && previous.LastAttemptAt.After(latest) {
				latest = *previous.LastAttemptAt
				careFirst = previous.ResourceKind == "issue"
			}
		}
		if s.options.Observe != nil {
			err = s.options.Observe(taskCtx, session, control)
		}
		for _, previous := range control.Tasks {
			if previous.Status == "interrupted" {
				careFirst = previous.ResourceKind == "pull_request"
				break
			}
		}
	}
	if err == nil && control != nil {
		for _, previous := range control.Tasks {
			if previous.RequestId != nil {
				careFirst = previous.ResourceKind == "pull_request"
				break
			}
		}
	}
	// An unacknowledged report settles before anything else is selected. The
	// coordinator keeps that attempt's task running until the report arrives,
	// so the other selector could only be refused, and its refusal would end
	// this poll before the report was ever sent again.
	if s.options.IssuePending != nil && s.options.IssuePending() {
		careFirst = false
	} else if s.options.CarePending != nil && s.options.CarePending() {
		careFirst = true
	}
	if err == nil && careFirst {
		selectCare()
	}
	if claim == nil && err == nil && s.options.NextIssue != nil {
		claim, err = s.options.NextIssue(taskCtx, session)
	}
	if claim == nil && err == nil && !careFirst {
		selectCare()
	}
	taskCancel()
	if err != nil {
		s.backoff(err)
		return
	}
	s.failureCount, s.lastError = 0, nil
	s.retryAt = time.Time{}
	s.mu.Lock()
	s.recoverAt = time.Time{}
	s.mu.Unlock()
	if claim == nil {
		return
	}
	s.lastIssue = claim.Target().Kind == "issue"
	s.mu.Lock()
	// A claim already sent when pause/stop arrived is active work and must settle.
	// Resource exclusion remains held until the executor and final report exit.
	for _, active := range s.tasks {
		if sameResource(active.claim.Target(), claim.Target()) || (active.claim.Target().Kind == "issue" && claim.Target().Kind == "issue") {
			s.mu.Unlock()
			_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "blocked", Message: "Coordinator returned a locally locked resource; no execution started"})
			reportCtx, reportCancel := context.WithTimeout(context.Background(), time.Second)
			defer reportCancel()
			_, _ = claim.Wait(reportCtx, "Resource still executing locally", time.Now().Add(time.Second))
			return
		}
	}
	taskCtx, taskCancel = context.WithCancel(s.options.Engine.ExecutionContext(context.Background()))
	active := &task{claim: claim, cancel: taskCancel, done: make(chan struct{})}
	s.tasks[claim.ID()] = active
	if s.draining {
		taskCancel()
	}
	s.mu.Unlock()
	target := claim.Target()
	_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Details: &localengine.TaskDetails{DurableTaskID: claim.TaskID(), AttemptID: claim.AttemptID(), AttemptOutcome: "running", CareEligibility: careEligibility(target), Dependencies: claim.DependencySummary(), ResourceKind: target.Kind, ResourceNumber: resourceNumber(target), Resource: resourceLabel(target), Trigger: "Current GitHub observation"}})
	go s.execute(taskCtx, active)
}
func (s *Scheduler) backoff(cause error) {
	s.failureCount = min(s.failureCount+1, 8)
	delay := time.Second * time.Duration(1<<s.failureCount)
	s.retryAt = time.Now().Add(delay)
	var provider interface{ RetryAt() time.Time }
	if errors.As(cause, &provider) && provider.RetryAt().After(s.retryAt) {
		s.retryAt = provider.RetryAt()
	}
	s.lastError = cause
	s.mu.Lock()
	s.recoverAt = s.retryAt
	s.mu.Unlock()
	s.health(cause)
}

func sameResource(a, b workerapi.ResourceTarget) bool {
	return a.Kind == b.Kind && (a.Number == nil) == (b.Number == nil) && (a.Number == nil || *a.Number == *b.Number)
}
func resourceLabel(target workerapi.ResourceTarget) string {
	if target.Number == nil {
		return target.Kind
	}
	return fmt.Sprintf("%s #%d", target.Kind, *target.Number)
}

// SignedOutDetail is the worker health detail while the coordinator refuses
// the machine login, revoked or of a disabled user.
const SignedOutDetail = "signed out; run `dirigent login`"

func (s *Scheduler) health(cause error) {
	health := localengine.Health{DevelopmentMode: s.options.DevelopmentMode, ExecutionBlocker: s.executionBlocker(), Coordinator: "connected", Webhook: "unknown", Version: buildinfo.Version, Update: "unknown", Protocol: string(workerv1.CurrentProtocolVersion)}
	if s.updateStatus != nil {
		health.Update = s.updateStatus()
	}
	if s.options.Providers != nil {
		health.Providers = s.options.Providers()
	}
	state, detail := "idle", "Rails coordinator connected"
	s.mu.Lock()
	draining := s.draining
	active := len(s.tasks)
	pending := len(s.pending) > 0
	session := s.session
	s.mu.Unlock()
	if session != nil {
		if status := session.CoordinatorStatus(); status != nil {
			health.Webhook = string(status.WebhookDelivery)
			detail = status.Detail
			health.Observation = observationHealth(status)
		}
	}
	if s.options.DevelopmentMode != "" {
		detail += "; development: " + s.options.DevelopmentMode
	}
	if active > 0 {
		state = "busy"
	}
	if cause != nil {
		health.Coordinator = "disconnected"
		state = "degraded"
		detail = fmt.Sprintf("Observation or coordinator unavailable: %s; next retry %s", boundedRedacted(s.options.Engine.Redact(cause.Error()), 300), s.retryAt.UTC().Format(time.RFC3339))
		if refusal, refused := workerapi.Refusal(cause); refused {
			health.Coordinator = "connected"
			detail = fmt.Sprintf("%s; checking again %s", boundedRedacted(s.options.Engine.Redact(refusal), 300), s.retryAt.UTC().Format(time.RFC3339))
		}
		if errors.Is(cause, workerapi.ErrSignedOut) {
			// The coordinator answered and refused the machine login. Only a
			// new login helps; the engine reads it at its next request.
			health.Coordinator = "signed_out"
			detail = SignedOutDetail
		}
		if errors.Is(cause, workerapi.ErrContractIncompatible) {
			state = "update_required"
			health.Coordinator = "incompatible"
			health.Update = "required"
			detail = "Worker contract or project policy changed; update or restart the worker before selecting work"
		}
	} else if s.options.Execute == nil {
		state = "degraded"
		detail = "Observation requires DIRIGENT_GITHUB_TOKEN; install a read-only token and restart"
	}
	if s.options.Degraded != nil && cause == nil {
		if warning := s.options.Degraded(); warning != "" {
			state = "degraded"
			detail = warning
		}
	}
	if outage := s.authenticationDetail(); outage != "" && cause == nil {
		state = "degraded"
		detail = outage
	}
	if pending {
		health.Coordinator = "cancellation_pending"
		state = "degraded"
		detail = "Local task cancelled; Rails confirmation pending; new claims blocked"
		if errors.Is(cause, workerapi.ErrSignedOut) {
			// Confirming the cancellation needs a working login.
			health.Coordinator = "signed_out"
			detail += "; " + SignedOutDetail
		}
	}
	if draining {
		state = "draining"
	}
	if cause != nil && s.options.DevelopmentMode != "" {
		detail += "; development: " + s.options.DevelopmentMode
	}
	status := s.options.Engine.Status()
	if status.State != state || status.Health != health || status.Detail != detail {
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: state, Message: detail, Health: &health})
	}
}

func resourceNumber(target workerapi.ResourceTarget) int64 {
	if target.Number != nil {
		return *target.Number
	}
	return 0
}

func observationHealth(status *workerv1.CoordinatorStatus) localengine.ObservationHealth {
	health := localengine.ObservationHealth{Monitoring: string(status.RepositoryMonitoring)}
	if status.Dependencies != nil {
		health.Dependencies = *status.Dependencies
	}
	if observation := status.Observation; observation != nil {
		health.Reported = true
		health.Tracked = observation.TrackedCount
		health.Queued = observation.QueuedCount
		health.Active = observation.ActiveCount
		health.Waiting = observation.WaitingCount
		health.Failed = observation.FailedCount
		health.NeedsAttention = observation.NeedsAttentionCount
		health.DependencyBlocked = observation.DependencyBlockedCount
		if observation.LastWebhookAt != nil {
			health.LastWebhook = observation.LastWebhookAt.UTC().Format(time.RFC3339)
		}
		health.Exclusions = "authors: " + strings.Join(observation.ExcludedAuthors, ", ") + "; labels: " + strings.Join(observation.ExcludedLabels, ", ")
	}
	return health
}

// SetUpdateStatus connects the read-only release status producer before Run.
func (s *Scheduler) SetUpdateStatus(status func() string) { s.updateStatus = status }

func (s *Scheduler) executionBlocker() string {
	if s.options.Engine.Status().Paused {
		return "paused"
	}
	if s.options.Execute == nil {
		return "execution_unavailable"
	}
	if s.options.ExecutionBlocker != nil {
		return s.options.ExecutionBlocker()
	}
	return "none"
}

func careEligibility(target workerapi.ResourceTarget) string {
	if target.Kind != "pull_request" {
		return ""
	}
	if target.WatchedBranch != "" {
		return "Watched same-repository branch; configured care requires fresh labels, authority, head and prerequisite checks"
	}
	if target.PublicationBranch != "" {
		return "Durable publication ownership confirmed; configured care requires fresh authority, head and prerequisite checks"
	}
	return "PR is not adopted for care; add dirigent:watch in GitHub and use Automatic development"
}

// Ownership is released only after execution and its final reports have stopped.
func (s *Scheduler) release() {
	if err := s.options.Engine.ExecutionStopped(); err != nil {
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "degraded", Message: "Execution stop could not be confirmed; ownership remains held: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.options.Client.ReleaseRun(ctx, s.options.Engine.ExecutionIdentity().RunId); err != nil {
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "degraded", Message: "Execution stopped, but ownership release failed; the project remains owned until release succeeds"})
	}
}

// Connect establishes authoritative ownership before startup succeeds.
func (s *Scheduler) Connect(ctx context.Context) error {
	session, err := s.options.Engine.Register(ctx, s.options.Client, s.options.Session)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.session = session
	s.mu.Unlock()
	return nil
}

// UseSession installs startup's acquired run before the scheduler begins polling.
func (s *Scheduler) UseSession(session *workerapi.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session = session
}
