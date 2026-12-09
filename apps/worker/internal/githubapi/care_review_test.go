package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestCareReviewRequiresCompleteCurrentApprovalAndThreadEvidence(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, name := range []string{"unprotected", "approved", "classic-required", "ruleset-required", "changes-requested", "unresolved-thread", "truncated-threads", "stale-head", "stale-base", "graphql-error", "rules-denied", "null-pr"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer read-only" {
					t.Error("missing read authorization")
				}
				if r.URL.Path == "/graphql" {
					var request struct {
						Query string `json:"query"`
					}
					json.NewDecoder(r.Body).Decode(&request)
					if r.Method != "POST" || !strings.HasPrefix(request.Query, "query(") || strings.Contains(request.Query, "mutation") {
						t.Fatal("not a read-only query")
					}
					if name == "graphql-error" {
						json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": []any{map[string]string{"message": "private error"}}})
						return
					}
					if name == "null-pr" {
						json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}})
						return
					}
					pr := map[string]any{"headRefOid": head, "baseRefOid": base, "state": "OPEN", "reviewDecision": nil, "mergeStateStatus": "CLEAN", "baseRef": map[string]any{"name": "main", "branchProtectionRule": nil}, "reviewThreads": map[string]any{"nodes": []any{map[string]bool{"isResolved": name != "unresolved-thread"}}, "pageInfo": map[string]bool{"hasNextPage": name == "truncated-threads"}}}
					if name == "classic-required" || name == "approved" {
						pr["baseRef"] = map[string]any{"name": "main", "branchProtectionRule": map[string]bool{"requiresApprovingReviews": true}}
					}
					if name == "approved" {
						pr["reviewDecision"] = "APPROVED"
					}
					if name == "changes-requested" {
						pr["reviewDecision"] = "CHANGES_REQUESTED"
					}
					if name == "stale-head" {
						pr["headRefOid"] = base
					}
					if name == "stale-base" {
						pr["baseRefOid"] = head
					}
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pr}}})
					return
				}
				if r.Method != "GET" || r.URL.Path != "/repos/acme/repo/rules/branches/main" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				if name == "rules-denied" {
					w.WriteHeader(403)
					return
				}
				rules := []any{}
				if name == "ruleset-required" {
					rules = append(rules, map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}})
				}
				json.NewEncoder(w).Encode(rules)
			}))
			defer server.Close()
			o, _ := NewObserver(server.URL, "read-only")
			number := int64(90)
			review, err := o.CareReview(context.Background(), workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo"}, head, base)
			wantReady := name == "unprotected" || name == "approved"
			if (err == nil && review.Ready(head, base)) != wantReady {
				t.Fatalf("review=%+v err=%v", review, err)
			}
			if err != nil && strings.Contains(err.Error(), "private error") {
				t.Fatal("raw provider error escaped")
			}
		})
	}
}

func TestCareReviewRequiresCompleteEvidenceOnEveryPage(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, mode := range []string{"complete", "missing-nodes", "missing-page", "missing-next", "missing-head"} {
		t.Run(mode, func(t *testing.T) {
			pages := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/graphql" {
					json.NewEncoder(w).Encode([]any{})
					return
				}
				pages++
				var request struct {
					Variables struct {
						Cursor *string `json:"cursor"`
					} `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				cursor := request.Variables.Cursor
				if pages == 1 && cursor != nil || pages == 2 && (cursor == nil || *cursor != "next") {
					t.Errorf("unexpected pagination cursor on request %d: %v", pages, cursor)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				threads := map[string]any{"nodes": []any{map[string]bool{"isResolved": pages == 1}}, "pageInfo": map[string]any{"hasNextPage": pages == 1, "endCursor": "next"}}
				pr := map[string]any{"headRefOid": head, "baseRefOid": base, "state": "OPEN", "baseRef": map[string]any{"name": "main"}, "reviewThreads": threads}
				if pages == 2 {
					switch mode {
					case "missing-nodes":
						delete(threads, "nodes")
					case "missing-page":
						delete(threads, "pageInfo")
					case "missing-next":
						threads["pageInfo"] = map[string]any{"endCursor": "last"}
					case "missing-head":
						delete(pr, "headRefOid")
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pr}}})
			}))
			defer server.Close()
			observer, _ := NewObserver(server.URL, "read-only")
			review, err := observer.CareReview(context.Background(), workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(90)), Repository: "acme/repo"}, head, base)
			if pages != 2 {
				t.Fatalf("read %d pages, want 2", pages)
			}
			if mode == "complete" {
				if err != nil || review == nil || review.UnresolvedThreads != 1 || review.Ready(head, base) {
					t.Fatalf("missed unresolved thread on second page: review=%+v err=%v", review, err)
				}
			} else if mode == "missing-head" {
				if !errors.Is(err, ErrStaleResource) {
					t.Fatalf("accepted missing current-head evidence: %v", err)
				}
			} else if !errors.Is(err, ErrIncompleteCareReview) {
				t.Fatalf("accepted incomplete thread page: review=%+v err=%v", review, err)
			}
		})
	}
}
