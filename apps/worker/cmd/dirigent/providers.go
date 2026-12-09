package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// providerChain builds one fallback host for a provider order. It resolves every
// provider in the developer's environment before any turn, so a missing
// installation fails at startup instead of mid-fallback; each turn resolves
// its provider again, so an upgrade needs no restart.
func providerChain(root string, order []controlroot.ProviderPolicy, timeout time.Duration, check func() error) (agenthost.Host, error) {
	providers := make([]agenthost.Provider, 0, len(order))
	for _, provider := range order {
		if _, err := resolveProvider(context.Background(), root, provider.Name); err != nil {
			return nil, err
		}
		host, err := localProvider(provider.Name, provider.Model, timeout, check)
		if err != nil {
			return nil, err
		}
		providers = append(providers, agenthost.Provider{Name: provider.Name, Host: recordingHost{host}})
	}
	return agenthost.NewFallback(providers)
}

// localProvider is the host for one provider with the developer's own sign-in.
// Claude tokens in the engine's environment take precedence over it.
func localProvider(name, model string, timeout time.Duration, check func() error) (agenthost.Host, error) {
	switch name {
	case "codex":
		return agenthost.Codex{CheckConfiguration: check, Model: model, Timeout: timeout}, nil
	case "claude":
		return agenthost.Claude{CheckConfiguration: check, Model: model, Timeout: timeout, OAuthToken: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"), APIKey: os.Getenv("ANTHROPIC_API_KEY")}, nil
	}
	return nil, fmt.Errorf("unsupported provider %s", name)
}

// resolveProvider finds a provider CLI as the developer's shell in root finds
// it and records it for worker health.
func resolveProvider(ctx context.Context, root, name string) (agenthost.Installation, error) {
	environment, err := devenv.Environment(ctx, root, devenv.Task{})
	if err != nil {
		return agenthost.Installation{}, err
	}
	installation, err := agenthost.ResolveInstallation(ctx, name, "", environment, root)
	if err != nil {
		installations.missing(name)
		return installation, fmt.Errorf("%s missing; install the %s CLI so your login shell finds it on PATH, then restart", providerLabel(name), name)
	}
	installations.record(installation)
	return installation, nil
}

func providerLabel(name string) string {
	if name == "claude" {
		return "Claude Code"
	}
	return "Codex"
}

// installations holds the provider installation each provider last resolved
// to, for worker health. One engine runs per process.
var installations = &providerInstallations{}

type providerInstallations struct {
	mu    sync.Mutex
	found map[string]agenthost.Installation
}

func (p *providerInstallations) record(installation agenthost.Installation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.found == nil {
		p.found = map[string]agenthost.Installation{}
	}
	p.found[installation.Provider] = installation
}

// missing shows a provider that a turn or startup check could not find, so
// health never keeps an installation that is gone.
func (p *providerInstallations) missing(name string) {
	p.record(agenthost.Installation{Provider: name, Path: "missing from PATH", Version: "not installed"})
}

// String lists the resolved providers in a stable order.
func (p *providerInstallations) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var listed []string
	for _, name := range []string{"claude", "codex"} {
		if installation, ok := p.found[name]; ok {
			listed = append(listed, installation.String())
		}
	}
	return strings.Join(listed, "; ")
}

// recordingHost records the installation each turn resolves to.
type recordingHost struct{ agenthost.Host }

func (host recordingHost) Run(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	resolved := request.Resolved
	request.Resolved = func(installation agenthost.Installation) {
		installations.record(installation)
		if resolved != nil {
			resolved(installation)
		}
	}
	result, err := host.Host.Run(ctx, request)
	var failure *agenthost.ProviderFailure
	if errors.As(err, &failure) && failure.Code == "prerequisite_unavailable" {
		installations.missing(failure.Provider)
	}
	return result, err
}

// reportedAgent records the provider each fallback attempt actually starts, so
// task views show who ran instead of the configured order.
type reportedAgent struct {
	agenthost.Host
	started func(string)
}

func (agent reportedAgent) Run(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	request.ProviderStarted = agent.started
	return agent.Host.Run(ctx, request)
}

func reportProvider(host agenthost.Host, engine *localengine.Engine, taskID string) agenthost.Host {
	return reportedAgent{Host: host, started: func(provider string) {
		_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: taskID, State: "running", Details: &localengine.TaskDetails{Provider: provider}})
	}}
}

// agentFailure classifies provider and fallback failures for care and for both
// implementation paths; it returns nil for other errors.
func agentFailure(err error) *scheduler.ExecutionFailure {
	var blocked *agenthost.FallbackBlocked
	if errors.As(err, &blocked) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureSafetyCheckFailed, Code: "fallback_blocked", Message: "Provider fallback blocked; inspect the current resource and task failure before reconciling again"}}
	}
	var provider *agenthost.ProviderFailure
	if !errors.As(err, &provider) {
		return nil
	}
	category := workerapi.FailureProvider
	message := provider.Provider + " agent turn failed: " + provider.Code + "; unfinished workspace discarded"
	switch provider.Code {
	case "prerequisite_unavailable":
		category = workerapi.FailureInvalidConfiguration
	case "schema_invalid_after_repair", "session_mismatch", "repair_session_unavailable":
		category = workerapi.FailureSafetyCheckFailed
	case "request_invalid":
		// The provider refused the request itself, so every retry would be
		// refused too. Stop the task and show the provider's own explanation.
		detail := provider.Message
		if detail == "" {
			detail = "no detail reported"
		}
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureInvalidConfiguration, Code: "provider_request_invalid", Permanent: true,
			Message: provider.Provider + " rejected the request as invalid and will not be retried: " + detail,
			Action:  "Correct the configured provider model or update Dirigent, then request the task again"}}
	case "usage_limited":
		// An availability wait: the next check follows the provider reset and
		// spends no retry budget.
		until := provider.AvailableAt(time.Now())
		message = agenthost.UsageLimitSummary(provider.Provider, provider.ResetAt) + "; waiting for the reset instead of retrying"
		if !until.Equal(provider.ResetAt) {
			message = agenthost.UsageLimitSummary(provider.Provider, provider.ResetAt) + "; checking again at " + until.Local().Format("2006-01-02 15:04 MST")
		}
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: category, Code: "provider_usage_limited", Message: message, Action: "Wait for the provider usage limit to reset or configure another provider"}, AvailableAt: until}
	case "unauthenticated":
		// A worker-wide wait: the scheduler starts no provider turn until an
		// authentication probe succeeds, and this task spends no retry budget.
		message = agenthost.AuthenticationSummary(provider.Provider) + "; waiting for authentication to be restored instead of retrying"
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: category, Code: scheduler.ProviderUnauthenticated, Message: message, Action: "Log in to " + provider.Provider + " again on the worker; waiting tasks resume after the next successful authentication check"}, AvailableAt: time.Now().Add(scheduler.AuthenticationRetry), Unauthenticated: provider.Provider}
	}
	return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: category, Code: "provider_" + provider.Code, Message: message}}
}

// probeAuthentication runs one disposable turn with the named provider's
// current login, so a worker paused on a failed login resumes once an operator
// logs in again. The provider reads its own login afresh on every probe.
func probeAuthentication(ctx context.Context, provider string) error {
	host, err := localProvider(provider, "", agenthost.AuthenticationProbeTimeout, nil)
	if err != nil {
		return err
	}
	return agenthost.ProbeAuthentication(ctx, host)
}
