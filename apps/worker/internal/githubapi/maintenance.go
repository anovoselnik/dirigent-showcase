package githubapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type MaintenanceProvider struct {
	CheckLocalPolicy    func() error
	BranchUpdate        controlroot.BranchUpdatePolicy
	Root                string
	Workspace           string
	Policy              controlroot.MaintenancePolicy
	AllowedPullRequests []int64
	Push                func(context.Context, string, string, workerapi.Maintenance, workerapi.EffectAuthorization) error
	// VerifyDelays are the waits between verification reads while GitHub has
	// not yet reflected an applied effect. Nil uses maintenanceVerifyDelays.
	VerifyDelays []time.Duration
}

// GitHub can briefly serve the pre-push head after a successful push. These
// backoff waits bound the re-reads to roughly 30 seconds in total.
var maintenanceVerifyDelays = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

func (p *MaintenanceProvider) helper() (*CommentExecutor, error) { return NewCommentExecutor(p.Root) }
func (p *MaintenanceProvider) readPR(ctx context.Context, t workerapi.ResourceTarget, token string) (pullRequestObservationResponse, error) {
	pr, err := p.readPRIdentity(ctx, t, token)
	if err == nil && t.BaseRef != "" {
		helper, helperErr := p.helper()
		if helperErr != nil {
			return pr, helperErr
		}
		r := &Revalidator{apiRoot: helper.apiRoot, client: helper.client, token: token}
		pr.Base.SHA, err = r.currentBase(ctx, t.Repository, pr.Base.Ref)
	}
	return pr, err
}
func (p *MaintenanceProvider) readPRIdentity(ctx context.Context, t workerapi.ResourceTarget, token string) (pullRequestObservationResponse, error) {
	var pr pullRequestObservationResponse
	helper, err := p.helper()
	if err != nil {
		return pr, err
	}
	owner, repo, number, err := pullRequestTarget(t)
	if err != nil {
		return pr, err
	}
	r := &Revalidator{apiRoot: helper.apiRoot, client: helper.client, token: token}
	err = r.get(ctx, []string{"repos", owner, repo, "pulls", strconv.FormatInt(number, 10)}, &pr)
	return pr, err
}
func (p *MaintenanceProvider) validatePR(t workerapi.ResourceTarget, m workerapi.Maintenance, pr pullRequestObservationResponse) error {
	if err := p.validatePRIdentity(t, m, pr); err != nil {
		return err
	}
	if pr.Base.SHA != m.BaseSHA || m.UpdateStrategy != "" && pr.Base.Ref != m.BaseRef {
		return ErrStaleResource
	}
	return nil
}
func (p *MaintenanceProvider) validatePRIdentity(t workerapi.ResourceTarget, m workerapi.Maintenance, pr pullRequestObservationResponse) error {
	if t.Number == nil || pr.Number != *t.Number || pr.State != "open" || !strings.EqualFold(pr.Head.Repo.FullName, t.Repository) || !strings.EqualFold(pr.Base.Repo.FullName, t.Repository) || pr.Head.Ref != m.Branch || m.Branch == t.DefaultBranch || !safeMaintenanceBranch(m.Branch) || m.ShadowEvidenceSHA != p.Policy.ShadowEvidenceSHA {
		return maintenanceDenied("PR maintenance authority is unavailable")
	}
	labels := []string{}
	for _, label := range pr.Labels {
		labels = append(labels, label.Name)
	}
	if m.Promotion != "" && t.PublicationBranch != pr.Head.Ref {
		return maintenanceDenied("draft promotion requires publication ownership")
	}
	if !p.Policy.Authorizes(p.AllowedPullRequests, controlroot.PRAuthority{OwnedBranch: t.PublicationBranch, WatchedBranch: t.WatchedBranch, Number: *t.Number, Repository: t.Repository, HeadRepository: pr.Head.Repo.FullName, DefaultBranch: t.DefaultBranch, Branch: pr.Head.Ref, Author: pr.User.Login, Labels: labels}) {
		return maintenanceDenied("non-managed PR requires explicit author, label and branch authority")
	}

	return nil
}
func (p *MaintenanceProvider) RecheckMaintenance(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
	if p.CheckLocalPolicy != nil {
		if err := p.CheckLocalPolicy(); err != nil {
			return err
		}
	}
	if err := maintenanceAuthorization(t, m, auth, true); err != nil {
		return err
	}
	pr, err := p.readPR(ctx, t, auth.Token)
	if err != nil {
		return err
	}
	if err := p.validatePR(t, m, pr); err != nil {
		return err
	}
	if m.UpdateStrategy != "" {
		if err := p.BranchUpdatePreflight(ctx, t, m, auth.Token); err != nil {
			return err
		}
	}
	if pr.Head.SHA != m.ExpectedHead {
		return ErrStaleResource
	}
	if m.Promotion != "" {
		return p.recheckPromotion(ctx, t, m, pr, auth.Token)
	}
	if m.WorkflowRunID != "" {
		return p.recheckCI(ctx, t, m, auth.Token)
	}
	if m.ThreadID != "" {
		_, err = p.readThread(ctx, t, m, auth.Token, "", true)
	}
	return err
}
func (p *MaintenanceProvider) ApplyMaintenance(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, marker string, auth workerapi.EffectAuthorization) (string, error) {
	if err := p.RecheckMaintenance(ctx, t, m, auth); err != nil {
		return "", err
	}
	if auth.Check == nil {
		return "", maintenanceDenied("maintenance requires live Rails authority")
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if m.Promotion != "" {
		return p.applyPromotion(ctx, t, m, auth)
	}
	if m.WorkflowRunID != "" {
		return p.applyCI(ctx, t, m, marker, auth)
	}
	if m.ThreadID == "" {
		push := p.Push
		if push == nil {
			push = PushMaintenance
			if m.UpdateStrategy != "" {
				push = PushBranchUpdate
			}
		}
		if err := push(ctx, p.Workspace, t.Repository, m, auth); err != nil {
			return "", err
		}
		return "github-commit:" + m.HeadSHA, nil
	}
	thread, err := p.readThread(ctx, t, m, auth.Token, marker, true)
	if err != nil {
		return "", err
	}
	if !thread.Replied {
		if err := p.replyToThread(ctx, t, m, marker, auth); err != nil {
			return "", err
		}
	}
	if thread.Resolved {
		return "github-thread:" + m.ThreadID, nil
	}
	if err := p.RecheckMaintenance(ctx, t, m, auth); err != nil {
		return "", err
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if err := maintenanceAuthorization(t, m, auth, true); err != nil {
		return "", err
	}
	var result struct {
		Resolve struct {
			Thread struct {
				ID       string `json:"id"`
				Resolved bool   `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	}
	err = p.graphQL(ctx, auth.Token, `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{id isResolved}}}`, map[string]any{"id": m.ThreadID}, &result)
	if err != nil {
		return "", err
	}
	if result.Resolve.Thread.ID != m.ThreadID || !result.Resolve.Thread.Resolved {
		return "", errors.New("thread resolution result is ambiguous")
	}
	return "github-thread:" + m.ThreadID, nil
}
func (p *MaintenanceProvider) InspectMaintenance(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, marker string, auth workerapi.EffectAuthorization) (string, bool, error) {
	if err := maintenanceAuthorization(t, m, auth, false); err != nil {
		return "", false, err
	}
	// An applied effect remains observable after its target moves. Fresh target
	// checks belong to RecheckMaintenance before any further mutation.
	pr, err := p.readPRIdentity(ctx, t, auth.Token)
	if err != nil {
		return "", false, err
	}
	if err := p.validatePRIdentity(t, m, pr); err != nil {
		return "", false, err
	}
	if m.Promotion != "" {
		if pr.Head.SHA != m.HeadSHA {
			return "", false, ErrStaleResource
		}
		return fmt.Sprintf("github-review-ready:%d:%s", *t.Number, m.HeadSHA), !pr.Draft, nil
	}
	if m.WorkflowRunID != "" {
		if pr.Head.SHA != m.HeadSHA {
			return "", false, ErrStaleResource
		}
		return p.inspectCI(ctx, t, m, auth.Token)
	}
	if m.ThreadID != "" {
		if pr.Head.SHA != m.HeadSHA {
			return "", false, ErrStaleResource
		}
		thread, err := p.readThread(ctx, t, m, auth.Token, marker, false)
		return "github-thread:" + m.ThreadID, thread.Resolved && thread.Replied, err
	}
	if pr.Head.SHA == m.HeadSHA {
		return "github-commit:" + m.HeadSHA, true, nil
	}
	if pr.Head.SHA != m.ExpectedHead {
		return "", false, ErrStaleResource
	}
	return "", false, nil
}
func maintenanceAuthorization(t workerapi.ResourceTarget, m workerapi.Maintenance, auth workerapi.EffectAuthorization, write bool) error {
	if t.Kind != "pull_request" || m.Validate() != nil {
		return maintenanceDenied("invalid maintenance target or payload")
	}
	permission := "repair"
	if m.Promotion != "" {
		permission = "promotion"
	}
	if m.UpdateStrategy == "merge" {
		permission = "update"
	}
	if m.UpdateStrategy == "rebase" {
		permission = "rewrite"
	}
	if m.ThreadID != "" {
		permission = "threads"
	}
	if m.WorkflowRunID != "" {
		permission = "ci"
	}
	if write {
		permission += ":write"
	} else {
		permission += ":read"
	}
	return validateEffectAuthorization(t, auth, permission, "maintenance")
}

type maintenanceThread struct{ Resolved, Replied bool }

func maintenanceReplyMarker(m workerapi.Maintenance) string {
	return fmt.Sprintf("<!-- dirigent-thread-reply:%x -->", sha256.Sum256([]byte(m.Key()+"\x00"+m.Body)))
}

var threadIntentPattern = regexp.MustCompile(`^<!-- dirigent-effect:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12} -->$`)

func stripThreadIntent(body string) string {
	const separator = "\n\n"
	index := strings.LastIndex(body, separator+"<!-- dirigent-effect:")
	if index >= 0 && threadIntentPattern.MatchString(body[index+len(separator):]) {
		return body[:index]
	}
	return body
}

func maintenanceReplyBody(m workerapi.Maintenance) string {
	return "Dirigent automated PR care\n\n" + m.Body + "\n\nReviewed PR head: `" + m.HeadSHA + "`.\n\n" + maintenanceReplyMarker(m)
}

func (p *MaintenanceProvider) readThread(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, token, marker string, write bool) (maintenanceThread, error) {
	if !slices.Contains(p.Policy.BotLogins, m.BotLogin) {
		return maintenanceThread{}, maintenanceDenied("thread bot is not explicitly configured")
	}
	var result struct {
		Node struct {
			ID         string `json:"id"`
			Resolved   bool   `json:"isResolved"`
			CanResolve bool   `json:"viewerCanResolve"`
			PR         struct {
				Number int64  `json:"number"`
				Head   string `json:"headRefOid"`
				Base   string `json:"baseRefOid"`
			} `json:"pullRequest"`
			Repository struct {
				Name string `json:"nameWithOwner"`
			} `json:"repository"`
			Comments struct {
				Nodes []struct {
					ID              string    `json:"id"`
					UpdatedAt       time.Time `json:"updatedAt"`
					Body            string    `json:"body"`
					ViewerDidAuthor bool      `json:"viewerDidAuthor"`
					Author          struct {
						Type  string `json:"__typename"`
						Login string `json:"login"`
					} `json:"author"`
				} `json:"nodes"`
				Page struct {
					HasNext bool `json:"hasNextPage"`
				} `json:"pageInfo"`
			} `json:"comments"`
		} `json:"node"`
	}
	err := p.graphQL(ctx, token, `query($id:ID!){node(id:$id){... on PullRequestReviewThread{id isResolved viewerCanResolve repository{nameWithOwner} pullRequest{number headRefOid baseRefOid} comments(first:100){nodes{id updatedAt body viewerDidAuthor author{__typename login}} pageInfo{hasNextPage}}}}}`, map[string]any{"id": m.ThreadID}, &result)
	if err != nil {
		return maintenanceThread{}, err
	}
	node := result.Node
	if t.Number == nil || node.ID != m.ThreadID || node.PR.Number != *t.Number || !strings.EqualFold(node.Repository.Name, t.Repository) || node.PR.Head != m.ExpectedHead || write && node.PR.Base != m.BaseSHA || len(node.Comments.Nodes) == 0 || node.Comments.Page.HasNext || write && !node.CanResolve && !node.Resolved {
		return maintenanceThread{}, maintenanceDenied("thread target, freshness, or resolution authority changed")
	}
	state := maintenanceThread{Resolved: node.Resolved}
	for i, comment := range node.Comments.Nodes {
		root := node.Comments.Nodes[0]
		feedbackMarker := workerapi.FeedbackMarker("reply", feedbackTarget("thread", FeedbackComment{ID: root.ID, Body: root.Body, UpdatedAt: root.UpdatedAt}))
		if i > 0 && comment.ViewerDidAuthor && comment.Author.Type == "Bot" && (strings.Contains(comment.Body, "<!-- dirigent-feedback-reply:") || strings.Contains(comment.Body, "<!-- dirigent-feedback-guidance:")) {
			if strings.Contains(comment.Body, feedbackMarker) {
				state.Replied = true
			}
			continue
		}
		if strings.Contains(comment.Body, "<!-- dirigent-thread-reply:") {
			if i == 0 || !comment.ViewerDidAuthor || comment.Author.Type != "Bot" || !strings.HasPrefix(comment.Body, "Dirigent automated PR care\n\n") {
				return maintenanceThread{}, maintenanceDenied("thread reply has conflicting ownership or content")
			}
			if strings.Contains(comment.Body, maintenanceReplyMarker(m)) {
				if stripThreadIntent(comment.Body) == comment.Body || stripThreadIntent(comment.Body) != maintenanceReplyBody(m) || (marker != "" && comment.Body != maintenanceReplyBody(m)+"\n\n"+marker) || state.Replied {
					return maintenanceThread{}, maintenanceDenied("thread reply has conflicting ownership or content")
				}
				state.Replied = true
			}
			continue
		}
		if comment.Author.Type != "Bot" || comment.Author.Login != m.BotLogin {
			return maintenanceThread{}, maintenanceDenied("human or unconfigured review threads are observation-only")
		}
	}
	if write && !state.Replied && len(node.Comments.Nodes) >= 100 {
		return maintenanceThread{}, maintenanceDenied("thread has no room for a reply within the inspection bound")
	}
	return state, nil
}
func (p *MaintenanceProvider) replyToThread(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, marker string, auth workerapi.EffectAuthorization) error {
	if !threadIntentPattern.MatchString(marker) {
		return errors.New("thread reply requires a controller intent marker")
	}
	if err := p.RecheckMaintenance(ctx, t, m, auth); err != nil {
		return err
	}
	if err := auth.Check(ctx); err != nil {
		return err
	}
	if err := maintenanceAuthorization(t, m, auth, true); err != nil {
		return err
	}
	var result struct {
		Reply struct {
			Comment struct {
				ID string `json:"id"`
			} `json:"comment"`
		} `json:"addPullRequestReviewThreadReply"`
	}
	err := p.graphQL(ctx, auth.Token, `mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}`, map[string]any{"id": m.ThreadID, "body": maintenanceReplyBody(m) + "\n\n" + marker}, &result)
	if err != nil {
		return err
	}
	if result.Reply.Comment.ID == "" {
		return errors.New("thread reply result is ambiguous; inspect before retry")
	}
	thread, err := p.readThread(ctx, t, m, auth.Token, marker, true)
	if err != nil {
		return err
	}
	if !thread.Replied {
		return errors.New("thread reply was not observed; inspect before retry")
	}
	return nil
}

func (p *MaintenanceProvider) graphQL(ctx context.Context, token, query string, variables map[string]any, destination any) error {
	helper, err := p.helper()
	if err != nil {
		return err
	}
	endpoint := *helper.apiRoot
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/graphql"
	body, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	helper.authorize(request, token)
	request.Header.Set("Content-Type", "application/json")
	var response struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := helper.performJSON(request, &response); err != nil {
		return err
	}
	if len(response.Errors) > 0 || len(response.Data) == 0 {
		return errors.New("GitHub GraphQL operation failed; inspect the intent before retry")
	}
	return json.Unmarshal(response.Data, destination)
}

func (p *MaintenanceProvider) Verify(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, identity, intentID, readToken string) error {
	permission := "repair:read"
	if m.Promotion != "" {
		permission = "promotion:read"
	}
	if m.UpdateStrategy == "merge" {
		permission = "update:read"
	}
	if m.UpdateStrategy == "rebase" {
		permission = "rewrite:read"
	}
	if m.ThreadID != "" {
		permission = "threads:read"
	}
	if m.WorkflowRunID != "" {
		permission = "ci:read"
	}
	delays := p.VerifyDelays
	if delays == nil {
		delays = maintenanceVerifyDelays
	}
	for attempt := 0; ; attempt++ {
		actual, found, err := p.InspectMaintenance(ctx, t, m, "<!-- dirigent-effect:"+intentID+" -->", workerapi.EffectAuthorization{Token: readToken, ExpiresAt: time.Now().Add(time.Minute), Repository: t.Repository, Permission: permission})
		if err != nil {
			return err
		}
		// A visible effect with another identity is a conflict, not lag.
		if found && actual != identity {
			return errors.New("maintenance effect has not been verified")
		}
		if found {
			return nil
		}
		if attempt >= len(delays) {
			return errors.New("maintenance effect has not been verified")
		}
		timer := time.NewTimer(delays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

var ErrMaintenanceAuthority = errors.New("maintenance safety check failed")

func maintenanceDenied(message string) error {
	return fmt.Errorf("%w: %s", ErrMaintenanceAuthority, message)
}
