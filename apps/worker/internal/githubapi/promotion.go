package githubapi

import (
	"context"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"time"
)

func (p *MaintenanceProvider) recheckPromotion(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, pr pullRequestObservationResponse, token string) error {
	if !pr.Draft || pr.NodeID == "" {
		return maintenanceDenied("promotion requires an open owned draft")
	}
	helper, err := p.helper()
	if err != nil {
		return err
	}
	observer := &Observer{revalidator: &Revalidator{apiRoot: helper.apiRoot, client: helper.client, token: token}, now: time.Now}
	current, err := observer.Observe(ctx, t)
	if err != nil {
		return err
	}
	current.CareReview, err = observer.CareReview(ctx, t, m.HeadSHA, m.BaseSHA)
	if err != nil {
		return err
	}
	if !current.Draft || current.HeadSHA != m.HeadSHA || current.BaseSHA != m.BaseSHA || !current.ReviewReady() {
		return maintenanceDenied("draft remains blocked by current-head checks or review findings")
	}
	return nil
}
func (p *MaintenanceProvider) applyPromotion(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, auth workerapi.EffectAuthorization) (string, error) {
	// GitHub promotion has no expected-head argument. Refresh gates, authority and
	// identity immediately before mutation; inspect lost responses through intent.
	if err := p.RecheckMaintenance(ctx, t, m, auth); err != nil {
		return "", err
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	pr, err := p.readPR(ctx, t, auth.Token)
	if err != nil {
		return "", err
	}
	if err := p.validatePR(t, m, pr); err != nil {
		return "", err
	}
	if !pr.Draft || pr.Head.SHA != m.HeadSHA || pr.NodeID == "" {
		return "", ErrStaleResource
	}
	if err := maintenanceAuthorization(t, m, auth, true); err != nil {
		return "", err
	}
	var result struct {
		Ready struct {
			PR struct {
				ID    string `json:"id"`
				Head  string `json:"headRefOid"`
				Draft bool   `json:"isDraft"`
				State string `json:"state"`
			} `json:"pullRequest"`
		} `json:"markPullRequestReadyForReview"`
	}
	err = p.graphQL(ctx, auth.Token, `mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{id headRefOid isDraft state}}}`, map[string]any{"id": pr.NodeID}, &result)
	if err != nil {
		return "", err
	}
	if result.Ready.PR.ID != pr.NodeID || result.Ready.PR.Head != m.HeadSHA || result.Ready.PR.Draft || result.Ready.PR.State != "OPEN" {
		return "", errors.New("draft promotion result is ambiguous; inspect before retry")
	}
	return fmt.Sprintf("github-review-ready:%d:%s", *t.Number, m.HeadSHA), nil
}
