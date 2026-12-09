package agenthost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

type Provider struct {
	Name string
	Host Host
}

// FallbackBlocked requires recovery before another provider can run.
type FallbackBlocked struct{ Cause error }

func (e *FallbackBlocked) Error() string { return "fallback blocked: " + e.Cause.Error() }
func (e *FallbackBlocked) Unwrap() error { return e.Cause }

type Fallback struct {
	providers []Provider
	mu        sync.Mutex
	// limited keeps each usage-limited provider's last failure until it is
	// available again, so later turns neither rerun it nor wait on it while
	// another configured provider can work.
	limited map[string]usageLimit
}

type usageLimit struct {
	failure *ProviderFailure
	until   time.Time
}

func NewFallback(providers []Provider) (*Fallback, error) {
	if len(providers) < 1 || len(providers) > 2 {
		return nil, errors.New("provider order must contain one or two explicit providers")
	}
	seen := map[string]bool{}
	for _, p := range providers {
		if (p.Name != "codex" && p.Name != "claude") || seen[p.Name] || p.Host == nil {
			return nil, errors.New("provider order contains an unsupported, duplicate, or missing provider")
		}
		seen[p.Name] = true
	}
	return &Fallback{providers: append([]Provider{}, providers...), limited: map[string]usageLimit{}}, nil
}
func (f *Fallback) Run(ctx context.Context, request Request) (Result, error) {
	providers := f.providers
	if request.Provider != "" {
		providers = nil
		for _, provider := range f.providers {
			if provider.Name == request.Provider {
				providers = []Provider{provider}
			}
		}
		if providers == nil {
			return Result{}, fmt.Errorf("provider %s is no longer configured; restart the task", request.Provider)
		}
	}
	providers, limited := f.available(providers, time.Now())
	if len(providers) == 0 {
		return Result{}, limited
	}
	var last error
	for index, provider := range providers {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if index > 0 {
			if request.EffectsStarted || request.CheckBaseline == nil {
				return Result{}, fallbackBlocked(last, errors.New("no known pre-effect workspace baseline"))
			}
			if err := request.CheckBaseline(ctx); err != nil {
				return Result{}, fallbackBlocked(last, fmt.Errorf("workspace baseline changed: %w", err))
			}
		}
		if request.ProviderStarted != nil {
			request.ProviderStarted(provider.Name)
		}
		if request.Activity != nil {
			request.Activity(fmt.Sprintf("Provider %s attempt %d started", provider.Name, index+1))
		}
		result, err := provider.Host.Run(ctx, request)
		f.record(provider.Name, err)
		if err == nil {
			result.Provider = provider.Name
			return result, nil
		}
		last = err
		if request.Activity != nil {
			request.Activity(fmt.Sprintf("Provider %s attempt %d failed; workspace preserved", provider.Name, index+1))
		}
	}
	if _, earliest := f.available(f.providers, time.Now()); earliest != nil && usageLimited(last) {
		return Result{}, earliest
	}
	return Result{}, last
}

// available drops providers still inside a recorded usage limit. When none
// remain it returns the limit that clears first.
func (f *Fallback) available(providers []Provider, now time.Time) ([]Provider, *ProviderFailure) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ready []Provider
	var earliest *usageLimit
	for _, provider := range providers {
		limit, found := f.limited[provider.Name]
		if !found || !now.Before(limit.until) {
			delete(f.limited, provider.Name)
			ready = append(ready, provider)
			continue
		}
		if earliest == nil || limit.until.Before(earliest.until) {
			earliest = &limit
		}
	}
	if len(ready) > 0 || earliest == nil {
		return ready, nil
	}
	return nil, earliest.failure
}

func (f *Fallback) record(name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var failure *ProviderFailure
	if errors.As(err, &failure) && failure.UsageLimited() {
		// Fix bounded backoff once, so repeated checks cannot extend it.
		f.limited[name] = usageLimit{failure: failure, until: failure.AvailableAt(time.Now())}
	} else if err == nil {
		delete(f.limited, name)
	}
}

func usageLimited(err error) bool {
	var failure *ProviderFailure
	return errors.As(err, &failure) && failure.UsageLimited()
}

// A usage limit or failed login ends a turn without a usable result. When no
// safe handover to another provider exists, waiting for availability replaces
// the recovery stop. A timed-out turn stays a timeout so its partial progress
// can be resumed, and a request the provider refused as invalid stays that
// refusal, so the task stops with the provider's explanation.
func fallbackBlocked(last, cause error) error {
	var timedOut *TurnTimedOut
	var failure *ProviderFailure
	if usageLimited(last) || errors.As(last, &failure) && (failure.Unauthenticated() || failure.RequestInvalid()) || errors.As(last, &timedOut) {
		return last
	}
	return &FallbackBlocked{cause}
}
