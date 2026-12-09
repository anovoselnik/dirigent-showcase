package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDraftPromotionFreshnessAndRecovery(t *testing.T) {
	for _, mode := range []string{"ready", "lost-response", "pending", "failed", "thread", "changes-requested", "unowned", "fork", "closed", "non-draft", "stale-head", "stale-base", "revoked", "head-before-write"} {
		t.Run(mode, func(t *testing.T) {
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			currentHead, currentBase, draft, mutations := head, base, true, 0
			target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/repo", Number: pointer(int64(61)), DefaultBranch: "main", PublicationBranch: "dirigent/issue-61", ObservedBaseline: "pull_request:61:" + head}
			if mode == "unowned" {
				target.PublicationBranch = ""
			}
			if mode == "stale-head" {
				currentHead = strings.Repeat("c", 40)
			}
			if mode == "stale-base" {
				currentBase = strings.Repeat("c", 40)
			}
			if mode == "non-draft" {
				draft = false
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/repos/acme/repo/pulls/61":
					state, repo := "open", "acme/repo"
					if mode == "closed" {
						state = "closed"
					}
					if mode == "fork" {
						repo = "other/repo"
					}
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "node_id": "PR_61", "state": state, "updated_at": "2026-09-04T09:00:00Z", "draft": draft, "mergeable": true, "mergeable_state": "blocked", "head": map[string]any{"ref": "dirigent/issue-61", "sha": currentHead, "repo": map[string]string{"full_name": repo}}, "base": map[string]any{"ref": "main", "sha": currentBase, "repo": map[string]string{"full_name": "acme/repo"}}})
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					status, conclusion := "completed", "success"
					if mode == "pending" {
						status = "in_progress"
						conclusion = ""
					}
					if mode == "failed" {
						conclusion = "failure"
					}
					json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{map[string]string{"status": status, "conclusion": conclusion, "head_sha": currentHead}}})
				case strings.HasSuffix(r.URL.Path, "/reviews"), strings.Contains(r.URL.Path, "/rules/branches/"):
					fmt.Fprint(w, `[]`)
				case r.URL.Path == "/graphql":
					var request struct {
						Query string `json:"query"`
					}
					json.NewDecoder(r.Body).Decode(&request)
					if strings.HasPrefix(request.Query, "mutation") {
						if !strings.Contains(request.Query, "markPullRequestReadyForReview") {
							t.Errorf("unexpected mutation %s", request.Query)
						}
						mutations++
						draft = false
						if mode == "lost-response" {
							w.WriteHeader(502)
							return
						}
						json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{"pullRequest": map[string]any{"id": "PR_61", "headRefOid": currentHead, "isDraft": false, "state": "OPEN"}}}})
						return
					}
					decision := "REVIEW_REQUIRED"
					if mode == "changes-requested" {
						decision = "CHANGES_REQUESTED"
					}
					threads := []any{}
					if mode == "thread" {
						threads = append(threads, map[string]bool{"isResolved": false})
					}
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": currentHead, "baseRefOid": currentBase, "state": "OPEN", "reviewDecision": decision, "mergeStateStatus": "BLOCKED", "baseRef": map[string]any{"name": "main", "branchProtectionRule": map[string]bool{"requiresApprovingReviews": true}}, "reviewThreads": map[string]any{"nodes": threads, "pageInfo": map[string]bool{"hasNextPage": false}}}}}})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			p := &MaintenanceProvider{Root: server.URL, Policy: controlroot.MaintenancePolicy{AutomaticOwned: true}}
			m := workerapi.Maintenance{Promotion: "review", BaseSHA: base, HeadSHA: head, ExpectedHead: head, Branch: "dirigent/issue-61", Body: "Worker review and verification passed"}
			checks := 0
			auth := workerapi.EffectAuthorization{Token: "fixture", Repository: target.Repository, Permission: "promotion:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error {
				checks++
				if mode == "revoked" {
					return errors.New("revoked")
				}
				if mode == "head-before-write" && checks == 2 {
					currentHead = strings.Repeat("d", 40)
				}
				return nil
			}}
			id, err := p.ApplyMaintenance(context.Background(), target, m, "intent", auth)
			if mode == "ready" {
				if err != nil || mutations != 1 || id == "" {
					t.Fatalf("id=%s mutations=%d err=%v", id, mutations, err)
				}
			} else if mode == "lost-response" {
				if err == nil || mutations != 1 {
					t.Fatalf("mutations=%d err=%v", mutations, err)
				}
			} else if err == nil || mutations != 0 {
				t.Fatalf("unsafe promotion mutations=%d err=%v", mutations, err)
			}
			if mode == "ready" || mode == "lost-response" {
				auth.Permission = "promotion:read"
				for range 2 {
					actual, found, err := p.InspectMaintenance(context.Background(), target, m, "intent", auth)
					if err != nil || !found || actual != "github-review-ready:61:"+head {
						t.Fatalf("recovery %s %t %v", actual, found, err)
					}
				}
				if mutations != 1 {
					t.Fatal("recovery duplicated mutation")
				}
			}
		})
	}
}
