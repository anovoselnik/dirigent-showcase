package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type FeedbackProvider struct {
	*CommentExecutor
	BotLogins        []string
	CheckLocalPolicy func() error
}

func (p *FeedbackProvider) context(ctx context.Context, target workerapi.ResourceTarget, auth workerapi.EffectAuthorization) (FeedbackContext, error) {
	observer := &Observer{revalidator: &Revalidator{apiRoot: p.apiRoot, client: p.client, token: auth.Token}}
	return observer.FeedbackContext(ctx, target, p.BotLogins)
}

func (p *FeedbackProvider) RecheckFeedback(ctx context.Context, target workerapi.ResourceTarget, reply workerapi.FeedbackReply, auth workerapi.EffectAuthorization) error {
	_, err := p.checkedFeedback(ctx, target, reply, auth)
	return err
}

func (p *FeedbackProvider) checkedFeedback(ctx context.Context, target workerapi.ResourceTarget, reply workerapi.FeedbackReply, auth workerapi.EffectAuthorization) (FeedbackContext, error) {
	if p.CheckLocalPolicy != nil {
		if err := p.CheckLocalPolicy(); err != nil {
			return FeedbackContext{}, err
		}
	}
	if err := reply.Validate(); err != nil {
		return FeedbackContext{}, err
	}
	if err := feedbackAuthorization(target, auth, true); err != nil {
		return FeedbackContext{}, err
	}
	observer := &Observer{revalidator: &Revalidator{apiRoot: p.apiRoot, client: p.client, token: auth.Token}}
	if err := observer.revalidateCare(ctx, target, reply.HeadSHA, reply.BaseSHA, false, true); err != nil {
		return FeedbackContext{}, err
	}
	feedback, err := p.context(ctx, target, auth)
	if err != nil {
		return FeedbackContext{}, err
	}
	for _, item := range feedback.Items {
		if item.Target == reply.Target && item.CanRespond {
			return feedback, nil
		}
	}
	return FeedbackContext{}, ErrStaleResource
}

func (p *FeedbackProvider) InspectFeedback(ctx context.Context, target workerapi.ResourceTarget, reply workerapi.FeedbackReply, _ string, auth workerapi.EffectAuthorization) (string, bool, error) {
	if err := feedbackAuthorization(target, auth, false); err != nil {
		return "", false, err
	}
	feedback, err := p.context(ctx, target, auth)
	if err != nil {
		return "", false, err
	}
	identity, original := ownResponse(feedback, reply)
	// An answered finding is complete only once its thread is resolved too.
	if identity == "" || answersFinding(original, reply) && !original.Resolved {
		return "", false, nil
	}
	return identity, true, nil
}

// ownResponse returns the worker's published response to reply's revision and
// the revision itself, when present.
func ownResponse(feedback FeedbackContext, reply workerapi.FeedbackReply) (string, *Feedback) {
	var original *Feedback
	identity := ""
	marker := workerapi.FeedbackMarker(reply.Kind, reply.Target)
	for i, item := range feedback.Items {
		if item.Target == reply.Target {
			original = &feedback.Items[i]
		}
		if identity == "" && item.Own && strings.Contains(item.Body, marker) {
			identity = item.URL
		}
	}
	return identity, original
}

// answersFinding reports a reply that closes a Review finding Dirigent opened.
// A guidance request leaves the finding open for a human.
func answersFinding(original *Feedback, reply workerapi.FeedbackReply) bool {
	return original != nil && original.Finding != "" && original.Thread != "" && reply.Kind == "reply"
}

func (p *FeedbackProvider) PublishFeedback(ctx context.Context, target workerapi.ResourceTarget, reply workerapi.FeedbackReply, marker string, auth workerapi.EffectAuthorization) (string, error) {
	if auth.Check == nil || !strings.HasPrefix(marker, "<!-- dirigent-effect:") {
		return "", errors.New("feedback requires controller authority and a recorded action")
	}
	feedback, err := p.checkedFeedback(ctx, target, reply, auth)
	if err != nil {
		return "", err
	}
	var original *Feedback
	for i := range feedback.Items {
		if feedback.Items[i].Target == reply.Target {
			original = &feedback.Items[i]
			break
		}
	}
	if original == nil || !original.CanRespond {
		return "", ErrStaleResource
	}
	if identity, _ := ownResponse(feedback, reply); identity != "" {
		return p.resolveFinding(ctx, target, original, reply, identity, auth)
	}
	markers := workerapi.FeedbackMarker(reply.Kind, reply.Target)
	if reply.Disposition != "" && answersFinding(original, reply) {
		markers += "\n" + workerapi.DispositionMarker(reply.Disposition)
	}
	body := fmt.Sprintf("In response to %s\n\n%s\n\n%s\n%s", original.URL, reply.Body, markers, marker)
	if reply.Kind == "guidance" {
		body += "\n\nReply in this thread, or include this request's comment URL in your answer. Dirigent will use your answer in a fresh care pass."
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if err := feedbackAuthorization(target, auth, true); err != nil {
		return "", err
	}
	var identity string
	if original.Thread != "" {
		provider := &MaintenanceProvider{Root: p.apiRoot.String()}
		var response struct {
			Reply struct {
				Comment struct {
					URL string `json:"url"`
				} `json:"comment"`
			} `json:"addPullRequestReviewThreadReply"`
		}
		err = provider.graphQL(ctx, auth.Token, `mutation($thread:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$thread,body:$body}){comment{url}}}`, map[string]any{"thread": original.Thread, "body": body}, &response)
		identity = response.Reply.Comment.URL
	} else {
		endpoint, endpointErr := p.commentEndpoint(target)
		if endpointErr != nil {
			return "", endpointErr
		}
		data, _ := json.Marshal(map[string]string{"body": body})
		request, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(data))
		if requestErr != nil {
			return "", requestErr
		}
		p.authorize(request, auth.Token)
		request.Header.Set("Content-Type", "application/json")
		var response struct {
			URL string `json:"html_url"`
		}
		err = p.performJSON(request, &response)
		identity = response.URL
	}
	// An accepted write may lose its response. Inspect before the caller can
	// start another attempt; the same revision marker is also used after restart.
	if err != nil || identity == "" {
		var observed string
		current, inspectErr := p.context(ctx, target, auth)
		if inspectErr == nil {
			observed, _ = ownResponse(current, reply)
		}
		if observed == "" {
			return "", errors.Join(err, inspectErr, errors.New("feedback response is unconfirmed; inspect before retry"))
		}
		identity = observed
	}
	return p.resolveFinding(ctx, target, original, reply, identity, auth)
}

// resolveFinding resolves the thread of a Review finding Dirigent opened once
// its addressed or declined reply is published. Threads Dirigent did not open,
// human and mixed ones included, are never resolved here.
func (p *FeedbackProvider) resolveFinding(ctx context.Context, target workerapi.ResourceTarget, original *Feedback, reply workerapi.FeedbackReply, identity string, auth workerapi.EffectAuthorization) (string, error) {
	if !answersFinding(original, reply) || original.Resolved {
		return identity, nil
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if err := feedbackAuthorization(target, auth, true); err != nil {
		return "", err
	}
	provider := &MaintenanceProvider{Root: p.apiRoot.String()}
	var result struct {
		Resolve struct {
			Thread struct {
				ID       string `json:"id"`
				Resolved bool   `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	}
	err := provider.graphQL(ctx, auth.Token, `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{id isResolved}}}`, map[string]any{"id": original.Thread}, &result)
	if err == nil && result.Resolve.Thread.ID == original.Thread && result.Resolve.Thread.Resolved {
		return identity, nil
	}
	// A lost response may still have resolved the thread.
	current, inspectErr := p.context(ctx, target, auth)
	if inspectErr == nil {
		for _, item := range current.Items {
			if item.Target == original.Target && item.Resolved {
				return identity, nil
			}
		}
	}
	return "", errors.Join(err, inspectErr, errors.New("finding thread resolution is unconfirmed; inspect before retry"))
}

func feedbackAuthorization(t workerapi.ResourceTarget, auth workerapi.EffectAuthorization, write bool) error {
	permission := "guidance:read"
	if write || auth.Permission == "guidance:write" {
		permission = "guidance:write"
	}
	if t.Kind != "pull_request" {
		return errors.New("feedback requires a PR controller credential")
	}
	return validateEffectAuthorization(t, auth, permission, "guidance")
}
