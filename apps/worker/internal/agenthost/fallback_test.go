package agenthost_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
)

type hostFunc func(context.Context, agenthost.Request) (agenthost.Result, error)

func (f hostFunc) Run(ctx context.Context, r agenthost.Request) (agenthost.Result, error) {
	return f(ctx, r)
}

func TestFallbackContinuesWorkOnlyWithTheProducingProvider(t *testing.T) {
	calls := []string{}
	provider := func(name string) agenthost.Provider {
		return agenthost.Provider{Name: name, Host: hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
			calls = append(calls, name)
			return agenthost.Result{}, nil
		})}
	}
	host, err := agenthost.NewFallback([]agenthost.Provider{provider("codex"), provider("claude")})
	if err != nil {
		t.Fatal(err)
	}
	result, err := host.Run(context.Background(), agenthost.Request{})
	if err != nil || result.Provider != "codex" {
		t.Fatalf("result did not record its provider: %+v %v", result, err)
	}
	// A continuation of Claude's dirty workspace neither restarts the order nor
	// needs a clean baseline for its only provider.
	result, err = host.Run(context.Background(), agenthost.Request{Provider: "claude", CheckBaseline: func(context.Context) error { return errors.New("dirty") }})
	if err != nil || result.Provider != "claude" || !reflect.DeepEqual(calls, []string{"codex", "claude"}) {
		t.Fatalf("continuation calls=%v result=%+v err=%v", calls, result, err)
	}
	if _, err := host.Run(context.Background(), agenthost.Request{Provider: "other"}); err == nil {
		t.Fatal("continuation with an unconfigured provider accepted")
	}
}

func TestFallbackIsSerialAndRequiresAnUnchangedPreEffectBaseline(t *testing.T) {
	for _, mode := range []string{"clean", "dirty", "effect", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			calls := []string{}
			dirty := false
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
				calls = append(calls, "codex")
				if mode == "dirty" {
					dirty = true
				}
				if mode == "cancelled" {
					cancel()
				}
				return agenthost.Result{}, &agenthost.ProviderFailure{Provider: "codex", Code: "process_failed"}
			})
			second := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
				calls = append(calls, "claude")
				return agenthost.Result{Summary: "fallback"}, nil
			})
			host, err := agenthost.NewFallback([]agenthost.Provider{{Name: "codex", Host: first}, {Name: "claude", Host: second}})
			if err != nil {
				t.Fatal(err)
			}
			var started []string
			request := agenthost.Request{EffectsStarted: mode == "effect", CheckBaseline: func(context.Context) error {
				if dirty {
					return errors.New("changed")
				}
				return nil
			}, ProviderStarted: func(name string) { started = append(started, name) }}
			_, err = host.Run(ctx, request)
			if !reflect.DeepEqual(started, calls) {
				t.Fatalf("reported providers %v differ from providers run %v", started, calls)
			}
			if mode == "clean" {
				if err != nil || len(calls) != 2 {
					t.Fatalf("calls=%v err=%v", calls, err)
				}
			} else if mode == "dirty" || mode == "effect" {
				var blocked *agenthost.FallbackBlocked
				if !errors.As(err, &blocked) || len(calls) != 1 {
					t.Fatalf("unsafe fallback calls=%v err=%v", calls, err)
				}
			} else if err == nil || len(calls) != 1 {
				t.Fatalf("unsafe fallback calls=%v err=%v", calls, err)
			}
		})
	}
}

// When no safe handover exists, a request the first provider refused as
// invalid must stay that refusal: the task stops with the provider's message
// instead of a generic blocked fallback that runs the same request again.
func TestBlockedFallbackKeepsARejectedRequestAndItsMessage(t *testing.T) {
	rejected := &agenthost.ProviderFailure{Provider: "codex", Code: "request_invalid", Message: "HTTP 400: Invalid schema"}
	first := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		return agenthost.Result{}, rejected
	})
	second := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		t.Error("second provider ran without a safe handover")
		return agenthost.Result{}, nil
	})
	host, err := agenthost.NewFallback([]agenthost.Provider{{Name: "codex", Host: first}, {Name: "claude", Host: second}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Run(context.Background(), agenthost.Request{EffectsStarted: true})
	var blocked *agenthost.FallbackBlocked
	var failure *agenthost.ProviderFailure
	if errors.As(err, &blocked) || !errors.As(err, &failure) || !failure.RequestInvalid() || failure.Message != rejected.Message {
		t.Fatalf("rejected request lost behind a blocked fallback: %v", err)
	}
}

func TestFallbackWaitsOutUsageLimitsWithoutRerunningLimitedProviders(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	calls := []string{}
	limited := map[string]bool{"codex": true}
	provider := func(name string) agenthost.Provider {
		return agenthost.Provider{Name: name, Host: hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
			calls = append(calls, name)
			if limited[name] {
				return agenthost.Result{}, &agenthost.ProviderFailure{Provider: name, Code: "usage_limited", ResetAt: reset.Add(time.Duration(len(name)) * time.Minute)}
			}
			return agenthost.Result{Summary: name}, nil
		})}
	}
	host, err := agenthost.NewFallback([]agenthost.Provider{provider("codex"), provider("claude")})
	if err != nil {
		t.Fatal(err)
	}
	clean := agenthost.Request{CheckBaseline: func(context.Context) error { return nil }}
	result, err := host.Run(context.Background(), clean)
	if err != nil || result.Provider != "claude" || !reflect.DeepEqual(calls, []string{"codex", "claude"}) {
		t.Fatalf("usage-limited provider did not fall back: calls=%v result=%+v err=%v", calls, result, err)
	}
	// The limited provider is not rerun before its reset.
	calls = nil
	if result, err = host.Run(context.Background(), clean); err != nil || result.Provider != "claude" || !reflect.DeepEqual(calls, []string{"claude"}) {
		t.Fatalf("limited provider rerun before reset: calls=%v result=%+v err=%v", calls, result, err)
	}
	// With every provider limited, the turn waits for the earliest reset
	// without starting another process.
	limited["claude"] = true
	calls = nil
	if _, err = host.Run(context.Background(), clean); !reflect.DeepEqual(calls, []string{"claude"}) {
		t.Fatalf("calls=%v err=%v", calls, err)
	}
	calls = nil
	_, err = host.Run(context.Background(), clean)
	var failure *agenthost.ProviderFailure
	if len(calls) != 0 || !errors.As(err, &failure) || failure.Provider != "codex" || !failure.ResetAt.Equal(reset.Add(5*time.Minute)) {
		t.Fatalf("all-limited turn ran or lost the earliest reset: calls=%v err=%v", calls, err)
	}
}

func TestFallbackAfterEffectsReportsUsageLimitInsteadOfBlocking(t *testing.T) {
	calls := []string{}
	first := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "codex")
		return agenthost.Result{}, &agenthost.ProviderFailure{Provider: "codex", Code: "usage_limited"}
	})
	second := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "claude")
		return agenthost.Result{}, nil
	})
	host, err := agenthost.NewFallback([]agenthost.Provider{{Name: "codex", Host: first}, {Name: "claude", Host: second}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Run(context.Background(), agenthost.Request{EffectsStarted: true})
	var failure *agenthost.ProviderFailure
	var blocked *agenthost.FallbackBlocked
	if !errors.As(err, &failure) || !failure.UsageLimited() || errors.As(err, &blocked) || !reflect.DeepEqual(calls, []string{"codex"}) {
		t.Fatalf("usage limit after effects: calls=%v err=%v", calls, err)
	}
}

func TestFallbackAfterEffectsReportsFailedLoginInsteadOfBlocking(t *testing.T) {
	calls := []string{}
	first := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "claude")
		return agenthost.Result{}, &agenthost.ProviderFailure{Provider: "claude", Code: "unauthenticated"}
	})
	second := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "codex")
		return agenthost.Result{}, nil
	})
	host, err := agenthost.NewFallback([]agenthost.Provider{{Name: "claude", Host: first}, {Name: "codex", Host: second}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Run(context.Background(), agenthost.Request{EffectsStarted: true})
	var failure *agenthost.ProviderFailure
	var blocked *agenthost.FallbackBlocked
	if !errors.As(err, &failure) || !failure.Unauthenticated() || errors.As(err, &blocked) || !reflect.DeepEqual(calls, []string{"claude"}) {
		t.Fatalf("failed login after effects: calls=%v err=%v", calls, err)
	}
}

func TestFallbackKeepsTimedOutTurnWithChangesResumable(t *testing.T) {
	calls := []string{}
	first := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "codex")
		return agenthost.Result{}, &agenthost.TurnTimedOut{Provider: "codex", Summary: "Half done"}
	})
	second := hostFunc(func(context.Context, agenthost.Request) (agenthost.Result, error) {
		calls = append(calls, "claude")
		return agenthost.Result{}, nil
	})
	host, err := agenthost.NewFallback([]agenthost.Provider{{Name: "codex", Host: first}, {Name: "claude", Host: second}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Run(context.Background(), agenthost.Request{CheckBaseline: func(context.Context) error { return errors.New("dirty") }})
	var timedOut *agenthost.TurnTimedOut
	var blocked *agenthost.FallbackBlocked
	if !errors.As(err, &timedOut) || errors.As(err, &blocked) || !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(calls, []string{"codex"}) {
		t.Fatalf("timed-out turn with changes: calls=%v err=%v", calls, err)
	}
}
