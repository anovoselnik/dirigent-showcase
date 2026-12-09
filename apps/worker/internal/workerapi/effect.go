package workerapi

import (
	"context"
	"time"
)

type EffectAuthorization struct {
	// Check revalidates Rails authority before each write within a compound effect.
	Check      func(context.Context) error
	Token      string
	ExpiresAt  time.Time
	Repository string
	Permission string
}

type CommentMutation struct {
	Target        ResourceTarget
	Body          string
	Authorization EffectAuthorization
}

type CommentInspection struct {
	Target        ResourceTarget
	Marker        string
	Authorization EffectAuthorization
}

// RetryableProviderError means the provider explicitly rejected the request before accepting a mutation.
type RetryableProviderError struct{ Err error }

func (e *RetryableProviderError) Error() string { return e.Err.Error() }
func (e *RetryableProviderError) Unwrap() error { return e.Err }

type DefiniteProviderError struct {
	Code string
	Err  error
}

func (failure *DefiniteProviderError) Error() string { return failure.Err.Error() }
func (failure *DefiniteProviderError) Unwrap() error { return failure.Err }

type CommentExecutor interface {
	Recheck(context.Context, ResourceTarget, EffectAuthorization) error
	CreateComment(context.Context, CommentMutation) (providerIdentity string, err error)
	FindComment(context.Context, CommentInspection) (providerIdentity string, found bool, err error)
}

type EffectResult struct {
	ActionID         string
	Status           string
	ProviderIdentity string
}
