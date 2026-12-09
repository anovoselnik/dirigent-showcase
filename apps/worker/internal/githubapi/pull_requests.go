package githubapi

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type CareCandidate struct {
	Number                                                                        int64
	Draft                                                                         bool
	State, Author, Head, Branch, HeadRepository, BaseRef, BaseSHA, Body, Baseline string
	Labels                                                                        []string
	CreatedAt                                                                     time.Time
}

func careCandidate(pr pullRequestObservationResponse) (CareCandidate, error) {
	baseline, err := normalizedBaseline("pull_request", resourceResponse{Number: pr.Number, State: pr.State, Head: struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}{pr.Head.Ref, pr.Head.SHA}})
	labels := []string{}
	for _, label := range pr.Labels {
		labels = append(labels, label.Name)
	}
	return CareCandidate{Draft: pr.Draft, Number: pr.Number, State: pr.State, Author: pr.User.Login, Head: pr.Head.SHA, Branch: pr.Head.Ref, HeadRepository: pr.Head.Repo.FullName, BaseRef: pr.Base.Ref, BaseSHA: pr.Base.SHA, Body: pr.Body, Baseline: baseline, Labels: labels, CreatedAt: pr.CreatedAt}, err
}
func (o *Observer) DiscoverPullRequests(ctx context.Context, repository string) ([]CareCandidate, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok {
		return nil, errors.New("invalid repository")
	}
	candidates := []CareCandidate{}
	for page := 1; page <= 10; page++ {
		var batch []pullRequestObservationResponse
		if err := o.revalidator.getWithQuery(ctx, []string{"repos", owner, repo, "pulls"}, url.Values{"state": {"open"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}, &batch); err != nil {
			return nil, err
		}
		for _, pr := range batch {
			candidate, err := careCandidate(pr)
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, candidate)
		}
		if len(batch) < 100 {
			return candidates, nil
		}
	}
	return nil, errors.New("PR inventory exceeds 1000 entries; narrow the watched queue")
}
func (o *Observer) CareCandidate(ctx context.Context, target workerapi.ResourceTarget) (CareCandidate, error) {
	owner, repo, number, err := pullRequestTarget(target)
	if err != nil {
		return CareCandidate{}, err
	}
	var pr pullRequestObservationResponse
	if err = o.revalidator.get(ctx, []string{"repos", owner, repo, "pulls", strconv.FormatInt(number, 10)}, &pr); err != nil {
		return CareCandidate{}, err
	}
	candidate, err := careCandidate(pr)
	if err != nil {
		return candidate, err
	}
	if candidate.State == "open" {
		candidate.BaseSHA, err = o.revalidator.currentBase(ctx, target.Repository, candidate.BaseRef)
	}
	return candidate, err
}
func (pr CareCandidate) Selected(policy workerv1.CarePolicy) bool {
	if pr.State != "open" || !slices.Contains(pr.Labels, "dirigent:watch") {
		return false
	}
	for _, author := range policy.ExcludedAuthors {
		if strings.EqualFold(author, pr.Author) {
			return false
		}
	}
	for _, label := range policy.ExcludedLabels {
		if slices.Contains(pr.Labels, label) {
			return false
		}
	}
	return true
}
func (pr CareCandidate) Authority(target workerapi.ResourceTarget) controlroot.PRAuthority {
	return controlroot.PRAuthority{Number: pr.Number, Repository: target.Repository, DefaultBranch: target.DefaultBranch, HeadRepository: pr.HeadRepository, Branch: pr.Branch, Author: pr.Author, Labels: pr.Labels, Fork: !strings.EqualFold(pr.HeadRepository, target.Repository), OwnedBranch: target.PublicationBranch, WatchedBranch: target.WatchedBranch}
}
