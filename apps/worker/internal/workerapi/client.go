package workerapi

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"sync"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/httpclient"
)

// ErrContractIncompatible means Rails and this worker do not share the current
// coordinated protocol revision or project policy.
var ErrContractIncompatible = errors.New("worker contract incompatible; update Dirigent and the Rails coordinator to the same protocol revision " + string(workerv1.CurrentProtocolVersion))

type Client struct {
	sessionMu     sync.RWMutex
	latestSession *Session
	transport     *workerv1.ClientWithResponses
}

type SessionOptions struct {
	Execution     *workerv1.ExecutionIdentity
	ProjectID     int64
	ClientName    string
	ClientVersion string
}

type Session struct {
	statusMu          sync.RWMutex
	client            *Client
	response          workerv1.SessionResponse
	coordinatorStatus *workerv1.CoordinatorStatus
}

type Outcome struct {
	BranchUpdate  *workerv1.BranchUpdateOutcome
	EffectHead    string // Expected published head for the final controller fence.
	EffectApplied bool   // Local completion fence: the pass itself changed the PR.
	// ConsideredFeedback identifies the feedback a care pass reasoned about. It
	// stays local: the conclusion is reported only while it is still current.
	ConsideredFeedback     string
	CareFailure            *workerv1.CareFailure
	Care                   *workerv1.CareOutcome
	Summary                string
	Evidence               []Evidence
	Handoff                *Handoff
	PullRequestObservation *PullRequestObservation
	MergeReadiness         *MergeReadiness
}

type PullRequestObservation struct {
	HeadSHA     string
	BaseSHA     string
	BaseRef     string
	Draft       bool
	Fork        bool
	Mergeable   *bool
	MergeState  string
	Checks      PullRequestCheckSummary
	Reviews     PullRequestReviewSummary
	StartedAt   time.Time
	CompletedAt time.Time
	Duration    time.Duration
}

type PullRequestCheckSummary struct {
	Total      int
	Successful int
	Failed     int
	Pending    int
	Skipped    int
}

type PullRequestReviewSummary struct {
	Total            int
	Approved         int
	ChangesRequested int
	Commented        int
	Dismissed        int
}

type Evidence struct {
	Kind      EvidenceKind
	Result    EvidenceResult
	Summary   string
	Reference string
}

type EvidenceKind string

const (
	EvidenceTest        EvidenceKind = "test"
	EvidenceCheck       EvidenceKind = "check"
	EvidenceReview      EvidenceKind = "review"
	EvidenceObservation EvidenceKind = "observation"
)

type EvidenceResult string

const (
	EvidencePassed        EvidenceResult = "passed"
	EvidenceFailed        EvidenceResult = "failed"
	EvidenceWarning       EvidenceResult = "warning"
	EvidenceInformational EvidenceResult = "informational"
)

type Handoff struct {
	Summary          string
	UnresolvedAction string
}

type MergeReadinessDecision string

const (
	MergeReady    MergeReadinessDecision = "ready"
	MergeNotReady MergeReadinessDecision = "not_ready"
	MergeBlocked  MergeReadinessDecision = "blocked"
)

type MergeReadiness struct {
	Decision             MergeReadinessDecision
	HeadSHA              string
	WorkflowFingerprint  string
	EvidenceVersion      string
	PullRequest          MergeReadyPullRequest
	ChecksSummary        string
	ReviewEvidence       string
	ResolvedSpecEvidence []string
	Mention              string
	// RiskTier is the pull request's classification against the Risk tier
	// map on its target branch. It is reported only and grants nothing.
	RiskTier *RiskTier
}

// RiskTier is a Risk tier, or the reason no tier applies.
type RiskTier struct {
	Tier            string
	Reason          string
	Detail          string
	ChangedLines    int64
	MaxChangedLines int64
	OverLimit       bool
	ChangesPolicy   bool
	MapCommit       string
}

type MergeReadyPullRequest struct {
	Number int64
	Title  string
	URL    string
}

type ResourceTarget struct {
	OriginatingIssueNumber *int64
	PublicationBranch      string
	WatchedBranch          string
	BranchUpdatePolicy     string
	BranchOwned            bool
	BranchUpdateAllowed    bool
	BaseRef, BaseSHA       string
	DependencyFingerprint  string
	Prerequisites          string
	Repository             string
	DefaultBranch          string
	Kind                   string
	Number                 *int64
	ObservedBaseline       string
}

type Revalidator interface {
	Revalidate(context.Context, ResourceTarget) error
}

type RevalidatorFunc func(context.Context, ResourceTarget) error

func (function RevalidatorFunc) Revalidate(ctx context.Context, target ResourceTarget) error {
	return function(ctx, target)
}

type Failure struct {
	Category     FailureCategory
	Code         string
	Message      string
	Stage        string
	Verification string
	Action       string
	// Permanent marks a failure no automatic retry can clear, such as a request
	// the provider refuses as invalid. The task stops with its retry budget
	// spent until an operator requests it again.
	Permanent bool
}

type FailureCategory string

const (
	FailureNetwork              FailureCategory = "network"
	FailureGitHub               FailureCategory = "github"
	FailureCoordinator          FailureCategory = "coordinator"
	FailureProvider             FailureCategory = "provider"
	FailureInvalidConfiguration FailureCategory = "invalid_configuration"
	FailureMissingSkill         FailureCategory = "missing_skill"
	FailurePermissionDenied     FailureCategory = "permission_denied"
	FailureSafetyCheckFailed    FailureCategory = "safety_check_failed"
	FailureIneligible           FailureCategory = "ineligible"
	FailureNeedsHuman           FailureCategory = "needs_human"
)

type Disposition struct {
	Status        string
	WaitingReason *string
	RunAfter      *time.Time
}

// HTTPStatusError retains unstructured responses for bounded transport recovery.
type HTTPStatusError struct {
	Status    int
	Operation string
}

func (err *HTTPStatusError) Error() string {
	return fmt.Sprintf("worker API returned unexpected %s status %d", err.Operation, err.Status)
}

// Is reports a refused machine login as ErrSignedOut.
func (err *HTTPStatusError) Is(target error) bool {
	return target == ErrSignedOut && err.Status == http.StatusUnauthorized
}

type APIError struct {
	Code      workerv1.ErrorCode
	Message   string
	RequestID string
	Retryable bool
	// ActionURL is where a person fixes what the error describes, such as the
	// GitHub App installation page.
	ActionURL string
}

func (err *APIError) Error() string {
	return fmt.Sprintf("worker API %s: %s (request %s)", err.Code, err.Message, err.RequestID)
}

// Is reports a refused machine login as ErrSignedOut.
func (err *APIError) Is(target error) bool {
	return target == ErrSignedOut && err.Code == workerv1.Unauthenticated
}

// Refusal is the coordinator's own explanation when it answered and refused a
// request for a reason retrying cannot change. Such an answer is not an outage:
// the coordinator is reachable and its message says what must change.
func Refusal(err error) (string, bool) {
	var api *APIError
	if !errors.As(err, &api) || api.Retryable {
		return "", false
	}
	switch api.Code {
	case workerv1.GithubRejected, workerv1.Forbidden:
		return api.Message, true
	case workerv1.GithubAppRequired, workerv1.GithubConnectionRequired:
		if api.ActionURL != "" {
			return api.Message + " " + api.ActionURL, true
		}
		return api.Message, true
	case workerv1.TaskReportConflict:
		return "Coordinator refused a task report: " + api.Message, true
	}
	return "", false
}

// ReportRefused reports a task report the coordinator will never accept, such
// as one for an attempt it has already ended. Sending it again cannot succeed.
func ReportRefused(err error) bool {
	var api *APIError
	var status *HTTPStatusError
	return errors.As(err, &api) && !api.Retryable || errors.As(err, &status) && status.Status < 500
}

// NewClient authenticates every request with one machine login.
func NewClient(baseURL, login string) (*Client, error) {
	if login == "" {
		return nil, errors.New("machine login must not be empty")
	}
	return NewSignedInClient(baseURL, func() (string, error) { return login, nil })
}

// NewSignedInClient authenticates with the machine login that load returns.
// The login is read once and read again after the coordinator refuses it, so a
// running engine resumes after the user runs dirigent login again.
func NewSignedInClient(baseURL string, load func() (string, error)) (*Client, error) {
	transport, err := workerv1.NewClientWithResponses(
		baseURL,
		workerv1.WithHTTPClient(&signedInDoer{base: httpclient.New(0), load: load}),
	)
	if err != nil {
		return nil, fmt.Errorf("configure worker API client: %w", err)
	}
	// Parsing the embedded contract takes a noticeable part of a second on a
	// busy machine. Do it now so it never spends the deadline of the first
	// coordinator request; a load error resurfaces when a request is validated.
	_, _ = loadWorkerSpec()
	return &Client{transport: transport}, nil
}

type signedInDoer struct {
	base   workerv1.HttpRequestDoer
	load   func() (string, error)
	mu     sync.Mutex
	cached string
}

func (doer *signedInDoer) Do(request *http.Request) (*http.Response, error) {
	login, err := doer.login()
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+login)
	response, err := doer.base.Do(request)
	if err == nil && response.StatusCode == http.StatusUnauthorized {
		doer.mu.Lock()
		if doer.cached == login {
			doer.cached = ""
		}
		doer.mu.Unlock()
	}
	return response, err
}

func (doer *signedInDoer) login() (string, error) {
	doer.mu.Lock()
	defer doer.mu.Unlock()
	if doer.cached != "" {
		return doer.cached, nil
	}
	login, err := doer.load()
	if err != nil || login == "" {
		return "", fmt.Errorf("%w (%v)", ErrSignedOut, err)
	}
	doer.cached = login
	return login, nil
}

func (client *Client) OpenSession(ctx context.Context, options SessionOptions) (*Session, error) {
	request := workerv1.SessionRequest{
		Execution:       options.Execution,
		ProjectId:       options.ProjectID,
		ProtocolVersion: workerv1.CurrentProtocolVersion,
		ClientName:      options.ClientName,
		ClientVersion:   options.ClientVersion,
	}
	if err := validateSessionRequest(request); err != nil {
		return nil, fmt.Errorf("validate worker session request: %w", err)
	}
	response, err := client.transport.CreateWorkerSessionWithResponse(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("open worker session: %w", err)
	}
	if response.JSON201 != nil {
		if err := validateSessionResponse(*response.JSON201, options); err != nil {
			return nil, fmt.Errorf("validate worker session response: %w: %w", ErrContractIncompatible, err)
		}
		session := &Session{client: client, response: *response.JSON201, coordinatorStatus: response.JSON201.CoordinatorStatus}
		client.sessionMu.Lock()
		client.latestSession = session
		client.sessionMu.Unlock()
		return session, nil
	}
	err = sessionAPIError(response)
	if response.StatusCode() == http.StatusBadRequest {
		err = errors.Join(ErrContractIncompatible, err)
	}
	return nil, err
}

// DevelopmentMode is current project authority validated during session creation.
func (session *Session) DevelopmentMode() string {
	return string(session.response.DevelopmentMode)
}

// BranchUpdatePolicy is central project authority, separate from local execution.
func (session *Session) BranchUpdatePolicy() *workerv1.ProjectBranchUpdatePolicy {
	return &session.response.BranchUpdate
}

// PublicationPolicy is central project authority for newly created pull requests.
func (session *Session) PublicationPolicy() *workerv1.ProjectPublicationPolicy {
	return &session.response.Publication
}

// RepositoryFullName is the active Rails project binding, when advertised.
func (session *Session) RepositoryFullName() string {
	if session.response.Repository == nil {
		return ""
	}
	return session.response.Repository.NormalizedFullName
}

func (session *Session) ProjectID() int64 {
	return session.response.ProjectId
}

func (session *Session) CoordinatorStatus() *workerv1.CoordinatorStatus {
	session.statusMu.RLock()
	defer session.statusMu.RUnlock()
	return session.coordinatorStatus
}

func outcomeReport(outcome Outcome) *workerv1.TaskOutcome {
	evidence := make([]workerv1.OutcomeEvidence, 0, len(outcome.Evidence))
	for _, item := range outcome.Evidence {
		entry := workerv1.OutcomeEvidence{
			Kind:    workerv1.OutcomeEvidenceKind(item.Kind),
			Result:  workerv1.OutcomeEvidenceResult(item.Result),
			Summary: item.Summary,
		}
		if item.Reference != "" {
			entry.Reference = &item.Reference
		}
		evidence = append(evidence, entry)
	}
	request := workerv1.TaskOutcome{
		SchemaVersion: workerv1.TaskOutcomeSchemaVersionV1,
		Status:        workerv1.TaskOutcomeStatusSucceeded,
		Summary:       outcome.Summary,
		Evidence:      evidence,
		Care:          outcome.Care,
		CareFailure:   outcome.CareFailure,
	}
	if outcome.Handoff != nil {
		handoff := workerv1.OutcomeHandoff{Summary: outcome.Handoff.Summary}
		if outcome.Handoff.UnresolvedAction != "" {
			handoff.UnresolvedAction = &outcome.Handoff.UnresolvedAction
		}
		request.Handoff = &handoff
	}
	request.BranchUpdate = outcome.BranchUpdate
	if observation := outcome.PullRequestObservation; observation != nil {
		authority := workerv1.PullRequestObservationAuthority("observation_only")
		request.PullRequestObservation = &workerv1.PullRequestObservation{
			Authority:  &authority,
			HeadSha:    observation.HeadSHA,
			BaseSha:    observation.BaseSHA,
			BaseRef:    observation.BaseRef,
			Draft:      observation.Draft,
			Fork:       observation.Fork,
			Mergeable:  observation.Mergeable,
			MergeState: workerv1.PullRequestObservationMergeState(observation.MergeState),
			Checks: workerv1.PullRequestCheckSummary{
				Total:      observation.Checks.Total,
				Successful: observation.Checks.Successful,
				Failed:     observation.Checks.Failed,
				Pending:    observation.Checks.Pending,
				Skipped:    observation.Checks.Skipped,
			},
			Reviews: workerv1.PullRequestReviewSummary{
				Total:            observation.Reviews.Total,
				Approved:         observation.Reviews.Approved,
				ChangesRequested: observation.Reviews.ChangesRequested,
				Commented:        observation.Reviews.Commented,
				Dismissed:        observation.Reviews.Dismissed,
			},
			StartedAt:   observation.StartedAt,
			CompletedAt: observation.CompletedAt,
			DurationMs:  observation.Duration.Milliseconds(),
		}
	}
	if readiness := outcome.MergeReadiness; readiness != nil {
		mergeReadiness := workerv1.MergeReadiness{
			Decision:            workerv1.MergeReadinessDecision(readiness.Decision),
			HeadSha:             readiness.HeadSHA,
			WorkflowFingerprint: readiness.WorkflowFingerprint,
			EvidenceVersion:     readiness.EvidenceVersion,
			PullRequest: workerv1.MergeReadyPullRequest{
				Number: readiness.PullRequest.Number,
				Title:  readiness.PullRequest.Title,
				Url:    readiness.PullRequest.URL,
			},
			ChecksSummary:        readiness.ChecksSummary,
			ReviewEvidence:       readiness.ReviewEvidence,
			ResolvedSpecEvidence: append([]string{}, readiness.ResolvedSpecEvidence...),
		}
		if readiness.Mention != "" {
			mergeReadiness.Mention = &readiness.Mention
		}
		if tier := readiness.RiskTier; tier != nil {
			mergeReadiness.RiskTier = riskTierReport(*tier)
		}
		request.MergeReadiness = &mergeReadiness
	}
	return &request
}

func (session *Session) Heartbeat(
	ctx context.Context,
	healthState workerv1.HealthState,
	lifecycle ...workerv1.HeartbeatRequest,
) error {
	request := workerv1.HeartbeatRequest{HealthState: healthState}
	if len(lifecycle) > 0 {
		request.LifecycleTasks = lifecycle[0].LifecycleTasks
		request.ExecutionBlocker = lifecycle[0].ExecutionBlocker
	}
	if err := validateHeartbeatRequest(request); err != nil {
		return fmt.Errorf("validate worker heartbeat: %w", err)
	}
	// The same payload resent on a fresh connection only refreshes liveness.
	response, err := session.client.transport.CreateWorkerHeartbeatWithResponse(
		httpclient.WithIdempotentRetry(ctx),
		session.response.SessionId,
		request,
	)
	if err != nil {
		return fmt.Errorf("report worker heartbeat: %w", err)
	}
	if response.JSON200 != nil {
		if err := validateHeartbeatResponse(*response.JSON200, session.response); err != nil {
			return fmt.Errorf("validate worker heartbeat response: %w", err)
		}
		session.statusMu.Lock()
		session.coordinatorStatus = response.JSON200.CoordinatorStatus
		session.statusMu.Unlock()
		return nil
	}
	return firstAPIError(
		response.StatusCode(),
		"heartbeat",
		response.JSON400,
		response.JSON401,
		response.JSON403,
		response.JSON404,
	)
}

func sessionAPIError(response *workerv1.CreateWorkerSessionResponse) error {
	return firstAPIError(
		response.StatusCode(),
		"session",
		response.JSON409,
		response.JSON400,
		response.JSON401,
		response.JSON403,
		response.JSON404,
	)
}

func firstAPIError(statusCode int, operation string, envelopes ...*workerv1.WorkerError) error {
	for _, envelope := range envelopes {
		if envelope != nil {
			if err := validateAPIError(*envelope); err != nil {
				return err
			}
			return newAPIError(*envelope)
		}
	}
	return &HTTPStatusError{Status: statusCode, Operation: operation}
}

func newAPIError(envelope workerv1.WorkerError) error {
	apiError := &APIError{
		Code:      envelope.Error.Code,
		Message:   envelope.Error.Message,
		RequestID: envelope.Error.RequestId,
		Retryable: envelope.Error.Retryable,
	}
	if envelope.Error.ActionUrl != nil {
		apiError.ActionURL = *envelope.Error.ActionUrl
	}
	return apiError
}

// CareBranch identifies the explicitly adopted branch without inventing publication provenance.
func (t ResourceTarget) CareBranch() string {
	if t.WatchedBranch != "" {
		return t.WatchedBranch
	}
	return t.PublicationBranch
}

func (session *Session) Release(ctx context.Context) error {
	return session.client.ReleaseRun(ctx, session.response.SessionId)
}

func (client *Client) ReleaseRun(ctx context.Context, run uuid.UUID) error {
	response, err := client.transport.ReleaseWorkerSessionWithResponse(ctx, run, workerv1.ReleaseWorkerSessionJSONRequestBody{ExecutionStopped: true})
	if err != nil {
		return err
	}
	if response.StatusCode() == 204 || response.StatusCode() == 404 {
		return nil
	}
	return firstAPIError(response.StatusCode(), "release", response.JSON401, response.JSON403, response.JSON404, response.JSON409)
}

// NewExecution identifies a distinct one-shot owner. Long-lived engines supply
// the identity associated with their project-scoped local process lock instead.
func NewExecution(owner string) *workerv1.ExecutionIdentity {
	return &workerv1.ExecutionIdentity{EngineId: uuid.New(), RunId: uuid.New(), Owner: owner}
}

type FreshTask struct{ task *TaskAttempt }

func (f *FreshTask) Complete(ctx context.Context, outcome Outcome) error {
	return f.task.Complete(ctx, outcome)
}
func (f *FreshTask) Wait(ctx context.Context, reason string, at time.Time, outcome Outcome) (*Disposition, error) {
	return f.task.WaitOutcome(ctx, reason, at, &outcome)
}

func riskTierReport(tier RiskTier) *workerv1.RiskTierClassification {
	report := &workerv1.RiskTierClassification{ChangedLines: tier.ChangedLines, ChangesPolicy: tier.ChangesPolicy, MapCommit: tier.MapCommit}
	if tier.Tier != "" {
		report.Tier, report.OverLimit = &tier.Tier, &tier.OverLimit
	}
	if tier.Reason != "" {
		reason := workerv1.RiskTierClassificationReason(tier.Reason)
		report.Reason = &reason
	}
	if tier.Detail != "" {
		report.Detail = &tier.Detail
	}
	if tier.MaxChangedLines > 0 {
		report.MaxChangedLines = &tier.MaxChangedLines
	}
	return report
}

func riskTierFromReport(report workerv1.RiskTierClassification) *RiskTier {
	tier := &RiskTier{ChangedLines: report.ChangedLines, ChangesPolicy: report.ChangesPolicy, MapCommit: report.MapCommit}
	if report.Tier != nil {
		tier.Tier = *report.Tier
	}
	if report.Reason != nil {
		tier.Reason = string(*report.Reason)
	}
	if report.Detail != nil {
		tier.Detail = *report.Detail
	}
	if report.MaxChangedLines != nil {
		tier.MaxChangedLines = *report.MaxChangedLines
	}
	if report.OverLimit != nil {
		tier.OverLimit = *report.OverLimit
	}
	return tier
}
