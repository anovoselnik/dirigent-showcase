package githubapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type ResolvedCareContext = ResolvedSpecContext

// Retained for callers classifying PR-care context failures.
var ErrIncompleteCareSpec = ErrIncompleteSpec

// CareContext resolves declared issue, parent and planning references before
// care. Text stays local; References binds ready evidence to loaded sources.
func (o *Observer) CareContext(ctx context.Context, target workerapi.ResourceTarget, body string) (ResolvedCareContext, error) {
	var result ResolvedCareContext
	owner, repo, _, err := pullRequestTarget(target)
	if err != nil {
		return result, err
	}
	if len(body) > 32<<10 {
		return result, ErrIncompleteCareSpec
	}
	payload := struct {
		Body       string      `json:"pull_request_body"`
		Issues     []specIssue `json:"resolved_issues"`
		References []string    `json:"spec_references"`
	}{Body: body, Issues: []specIssue{}, References: []string{}}
	queue, err := declaredSpecLinks(body, owner, repo, true)
	if err != nil {
		return result, err
	}
	payload.Issues, err = resolveSpecIssues(ctx, queue, nil, o.revalidator.get)
	if err != nil {
		return result, err
	}
	for _, item := range payload.Issues {
		payload.References = append(payload.References, item.Reference)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	if len(data) > maximumSpecBytes {
		return result, ErrIncompleteCareSpec
	}
	return ResolvedCareContext{Text: string(data), References: payload.References, RequirementsDigest: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
}

func (o *Observer) RevalidateCare(ctx context.Context, target workerapi.ResourceTarget, head, base string) error {
	return o.revalidateCare(ctx, target, head, base, true, false)
}

// RevalidateCareHead checks the head this pass itself published instead of the
// head it first observed.
func (o *Observer) RevalidateCareHead(ctx context.Context, target workerapi.ResourceTarget, head, base string) error {
	return o.revalidateCare(ctx, target, head, base, false, false)
}
func (o *Observer) revalidateCare(ctx context.Context, target workerapi.ResourceTarget, head, base string, checkBaseline, sameRepository bool) error {
	owner, repo, number, err := pullRequestTarget(target)
	if err != nil {
		return err
	}
	var pr pullRequestObservationResponse
	if err := o.revalidator.get(ctx, []string{"repos", owner, repo, "pulls", strconv.FormatInt(number, 10)}, &pr); err != nil {
		return err
	}
	if !watchedPRMatches(target, pr) {
		return ErrStaleResource
	}
	if sameRepository && (!strings.EqualFold(pr.Head.Repo.FullName, target.Repository) || !strings.EqualFold(pr.Base.Repo.FullName, target.Repository)) {
		return errors.New("fork or unknown PR authority")
	}
	baseline, err := normalizedBaseline(target.Kind, resourceResponse{Number: pr.Number, State: pr.State, Head: struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}{Ref: pr.Head.Ref, SHA: pr.Head.SHA}})
	if err != nil {
		return err
	}
	if target.BaseRef != "" {
		current, err := o.revalidator.currentBase(ctx, target.Repository, pr.Base.Ref)
		if err != nil {
			return err
		}
		pr.Base.SHA = current
		if target.BaseRef != "" && target.BaseRef != pr.Base.Ref {
			return ErrStaleResource
		}
	}
	if checkBaseline && baseline != target.ObservedBaseline || pr.Head.SHA != head || pr.Base.SHA != base {
		return ErrStaleResource
	}
	if target.OriginatingIssueNumber != nil {
		token := o.revalidator.token
		if o.revalidator.tokenSource != nil {
			token, err = o.revalidator.tokenSource.Token(ctx)
			if err != nil {
				return err
			}
		}
		return verifyIssueLink(ctx, o.revalidator.apiRoot.String(), token, target.Repository, number, *target.OriginatingIssueNumber)
	}
	return nil
}

func watchedPRMatches(target workerapi.ResourceTarget, pr pullRequestObservationResponse) bool {
	if target.WatchedBranch == "" {
		return true
	}
	if target.WatchedBranch != pr.Head.Ref {
		return false
	}
	for _, label := range pr.Labels {
		if label.Name == "dirigent:watch" {
			return true
		}
	}
	return false
}
