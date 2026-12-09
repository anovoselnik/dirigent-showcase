package prcare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestRequirementsFenceAllowsReplyThenResolutionWithCurrentBotContext(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	reply := ""
	resolved := false
	mutations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any
		if r.Method == "GET" {
			if strings.HasSuffix(r.URL.Path, "/reviews") {
				data = []any{}
			} else {
				data = map[string]any{"number": 61, "state": "open", "labels": []map[string]string{{"name": "dirigent:watch"}}, "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "repo": map[string]string{"full_name": "acme/repo"}}}
			}
			json.NewEncoder(w).Encode(data)
			return
		}
		var req struct {
			Query     string
			Variables map[string]string
		}
		json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "addPullRequestReviewThreadReply") {
			mutations++
			reply = req.Variables["body"]
			data = map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]string{"id": "reply-1"}}}
		} else if strings.Contains(req.Query, "resolveReviewThread") {
			mutations++
			resolved = true
			data = map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"id": "PRRT_test", "isResolved": true}}}
		} else {
			comments := []any{map[string]any{"body": "Fix current finding", "author": map[string]string{"__typename": "Bot", "login": "reviewer[bot]"}}}
			if reply != "" {
				comments = append(comments, map[string]any{"body": reply, "viewerDidAuthor": true, "author": map[string]string{"__typename": "Bot", "login": "dirigent[bot]"}})
			}
			thread := map[string]any{"id": "PRRT_test", "isResolved": resolved, "viewerCanResolve": true, "repository": map[string]string{"nameWithOwner": "acme/repo"}, "pullRequest": map[string]any{"number": 61, "headRefOid": head, "baseRefOid": base}, "comments": map[string]any{"nodes": comments, "pageInfo": map[string]bool{"hasNextPage": false}}}
			if strings.Contains(req.Query, "node(id:") {
				data = map[string]any{"node": thread}
			} else {
				data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewThreads": map[string]any{"nodes": []any{thread}}}}}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	number := int64(61)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", WatchedBranch: "feature"}
	policy := controlroot.MaintenancePolicy{AutomaticOwned: true, BotLogins: []string{"reviewer[bot]"}}
	provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy}
	observer, _ := githubapi.NewObserver(server.URL, "read")
	controller := MaintenanceController{SpecContext: observer.CareContext}
	ctx := context.Background()
	before, err := controller.SpecContext(ctx, target, "")
	if err != nil {
		t.Fatal(err)
	}
	executor := specCheckedExecutor{MaintenanceExecutor: provider, check: func(ctx context.Context) error {
		return controller.revalidateSpec(ctx, target, "", before.RequirementsDigest)
	}}
	action := workerapi.Maintenance{BaseSHA: base, ExpectedHead: head, HeadSHA: head, Branch: "feature", Body: "Current finding verified", ThreadID: "PRRT_test", BotLogin: "reviewer[bot]"}
	auth := workerapi.EffectAuthorization{Token: "owner", Repository: target.Repository, Permission: "threads:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	_, err = executor.ApplyMaintenance(ctx, target, action, "<!-- dirigent-effect:11111111-1111-1111-1111-111111111111 -->", auth)
	if err != nil || !resolved || mutations != 2 {
		t.Fatalf("reply/resolve: %v resolved=%v mutations=%d", err, resolved, mutations)
	}
	after, err := controller.SpecContext(ctx, target, "")
	if err != nil || after.RequirementsDigest != before.RequirementsDigest {
		t.Fatal("reply changed the immutable requirements", err)
	}
}
