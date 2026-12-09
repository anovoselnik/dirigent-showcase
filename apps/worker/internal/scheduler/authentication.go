package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

// ProviderUnauthenticated classifies a provider turn whose login expired or is
// missing, apart from ordinary process failures.
const ProviderUnauthenticated = "provider_unauthenticated"

const (
	// AuthenticationRetry is the first wait before probing a failed provider
	// login; later probes back off to maximumAuthenticationRetry.
	AuthenticationRetry        = time.Minute
	maximumAuthenticationRetry = 15 * time.Minute
	// authenticationProbeBudget bounds one probe, including provider startup.
	authenticationProbeBudget = 2 * time.Minute
)

// authenticationOutage is a worker-wide failed provider login. While it lasts
// no new task starts, so no further turn fails the same way or spends budget.
type authenticationOutage struct {
	provider string
	failures int
	probeAt  time.Time
}

// authenticationFailed pauses new provider turns until a probe succeeds. A
// repeated report during the same outage keeps its current backoff.
func (s *Scheduler) authenticationFailed(provider string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authentication == nil {
		s.authentication = &authenticationOutage{provider: provider, probeAt: time.Now().Add(s.options.AuthenticationRetry)}
	}
}

// authenticationBlocked reports whether new tasks must wait for a provider
// login. A due probe runs on the polling goroutine, which never overlaps a
// task; once it succeeds waiting tasks are selected again without a request.
func (s *Scheduler) authenticationBlocked() bool {
	s.mu.Lock()
	outage := s.authentication
	if outage == nil {
		s.mu.Unlock()
		return false
	}
	provider, due := outage.provider, !time.Now().Before(outage.probeAt)
	s.mu.Unlock()
	if !due {
		return true
	}
	var err error
	if s.options.ProbeAuthentication != nil {
		ctx, cancel := context.WithTimeout(s.options.Engine.ExecutionContext(context.Background()), authenticationProbeBudget)
		err = s.options.ProbeAuthentication(ctx, provider)
		cancel()
	}
	s.mu.Lock()
	if err != nil {
		outage.failures = min(outage.failures+1, 8)
		outage.probeAt = time.Now().Add(min(s.options.AuthenticationRetry<<outage.failures, max(maximumAuthenticationRetry, s.options.AuthenticationRetry)))
		s.mu.Unlock()
		s.health(nil)
		return true
	}
	s.authentication = nil
	s.mu.Unlock()
	_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "idle", Message: provider + " authentication restored; waiting tasks resume"})
	s.health(nil)
	if s.options.WakeCare != nil {
		s.options.WakeCare()
	}
	if s.options.WakeIssues != nil {
		s.options.WakeIssues()
	}
	return false
}

// authenticationDetail is the status line for a current outage, or "".
func (s *Scheduler) authenticationDetail() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authentication == nil {
		return ""
	}
	outage := s.authentication
	return fmt.Sprintf("Provider unauthenticated: %s authentication expired or missing; new provider turns paused and waiting tasks keep their retry budget; log in to %s on this worker; next authentication check %s", outage.provider, outage.provider, outage.probeAt.UTC().Format(time.RFC3339))
}
