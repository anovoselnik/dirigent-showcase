package workerapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A response belongs to a feedback revision, independently of generated wording
// and the head produced by its repair. Only this identity crosses the task API.
type FeedbackReply struct {
	Target, Kind, Body, HeadSHA, BaseSHA string
	// Disposition is addressed or declined for a reply that answers a Review
	// finding. It is published as a marker so later review rounds read it.
	Disposition string
}

func (p FeedbackReply) Validate() error {
	if p.Disposition != "" && (p.Kind != "reply" || p.Disposition != FindingAddressed && p.Disposition != FindingDeclined) {
		return errors.New("invalid feedback response")
	}
	if !slices.Contains([]string{"reply", "guidance"}, p.Kind) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(p.Target) || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(p.HeadSHA) || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(p.BaseSHA) || strings.TrimSpace(p.Body) == "" || len(p.Body) > 4000 || strings.Contains(p.Body, "<!-- dirigent-") {
		return errors.New("invalid feedback response")
	}
	return nil
}

func FeedbackMarker(kind, target string) string {
	return "<!-- dirigent-feedback-" + kind + ":" + target + " -->"
}

type FeedbackExecutor interface {
	RecheckFeedback(context.Context, ResourceTarget, FeedbackReply, EffectAuthorization) error
	PublishFeedback(context.Context, ResourceTarget, FeedbackReply, string, EffectAuthorization) (string, error)
	InspectFeedback(context.Context, ResourceTarget, FeedbackReply, string, EffectAuthorization) (string, bool, error)
}

func (a *TaskAttempt) ExecuteFeedback(ctx context.Context, p FeedbackReply, executor FeedbackExecutor) (*EffectResult, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if executor == nil || a.target.Kind != "pull_request" {
		return nil, errors.New("feedback requires a PR controller")
	}
	kind := "reply_feedback"
	if p.Kind == "guidance" {
		kind = "request_guidance"
	}
	if a.mode == "observation_only" || !slices.Contains(a.carePolicy.AllowedKinds, kind) {
		return nil, errors.New("current project policy does not permit this feedback response")
	}
	key := fmt.Sprintf("feedback:%d:%s:%s", *a.target.Number, p.Kind, p.Target)
	return a.executeCareAction(ctx, key, kind, "", p.HeadSHA, p.HeadSHA, "", "guidance", feedbackAdapter{p, executor})
}

type feedbackAdapter struct {
	p        FeedbackReply
	executor FeedbackExecutor
}

func (a feedbackAdapter) Recheck(ctx context.Context, t ResourceTarget, auth EffectAuthorization) error {
	return a.executor.RecheckFeedback(ctx, t, a.p, auth)
}
func (a feedbackAdapter) Apply(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, error) {
	return a.executor.PublishFeedback(ctx, t, a.p, marker, auth)
}
func (a feedbackAdapter) Inspect(ctx context.Context, t ResourceTarget, marker string, auth EffectAuthorization) (string, bool, error) {
	return a.executor.InspectFeedback(ctx, t, a.p, marker, auth)
}

// Finding severities a PR review pass may raise.
const (
	FindingBlocking   = "blocking"
	FindingSuggestion = "suggestion"
)

// Dispositions of an answered Review finding.
const (
	FindingAddressed = "addressed"
	FindingDeclined  = "declined"
)

var (
	dispositionPattern = regexp.MustCompile(`<!-- dirigent-finding-disposition:(addressed|declined) -->`)
	reopenPattern      = regexp.MustCompile(`<!-- dirigent-finding-reopened:([A-Za-z0-9._-]{1,64}):([1-9][0-9]{0,2}) -->`)
)

// DispositionMarker marks the reply that answered a Review finding with its
// disposition.
func DispositionMarker(disposition string) string {
	return "<!-- dirigent-finding-disposition:" + disposition + " -->"
}

// ParseDisposition returns the disposition a finding reply is marked with.
func ParseDisposition(body string) string {
	if match := dispositionPattern.FindStringSubmatch(body); match != nil {
		return match[1]
	}
	return ""
}

// ReopenMarker marks the reply with which a Review round reopened an addressed
// finding that is not fixed.
func ReopenMarker(id string, round int) string {
	return fmt.Sprintf("<!-- dirigent-finding-reopened:%s:%d -->", id, round)
}

// ParseReopenMarker returns the finding and round a reopen reply is marked with.
func ParseReopenMarker(body string) (id string, round int, ok bool) {
	match := reopenPattern.FindStringSubmatch(body)
	if match == nil {
		return "", 0, false
	}
	fmt.Sscan(match[2], &round)
	return match[1], round, true
}

var findingMarkerPattern = regexp.MustCompile(`<!-- dirigent-review-finding:([A-Za-z0-9._-]{1,64}):(blocking|suggestion) -->`)

// FindingMarker marks the root comment of a Review finding thread with the
// finding's stable identity and severity, like the other effect markers.
func FindingMarker(id, severity string) string {
	return "<!-- dirigent-review-finding:" + id + ":" + severity + " -->"
}

// ParseFindingMarker returns the finding identity and severity a body is
// marked with.
func ParseFindingMarker(body string) (id, severity string, ok bool) {
	match := findingMarkerPattern.FindStringSubmatch(body)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}
