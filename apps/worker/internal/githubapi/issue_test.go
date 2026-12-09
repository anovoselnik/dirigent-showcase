package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestPublicationRecoveryAndLiveAuthority(t *testing.T) {
	number := int64(48)
	target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo", DefaultBranch: "main", ObservedBaseline: "issue:48:2026-09-07T00:00:00.000000Z"}
	publication := workerapi.Publication{BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Branch: "dirigent/issue-48", Title: "Implement the issue", Body: "Verified implementation. Run `npm run fix`; see /fix/handler.go. Parent: #12; prerequisite: other/repo#47. Fixes #12 and resolves other/repo#47."}
	var pushed, created, watched bool
	labelAvailable := false
	labelFailure := true
	labelResponseEmpty := false
	var body string
	linkIssue := int64(48)
	linkRepository, linkBase := "owner/repo", "main"
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped" {
			t.Error("missing scoped token")
		}
		var response any
		switch r.URL.Path {
		case "/graphql":
			response = issueLinkResponse(body, linkBase, linkRepository, linkIssue)

		case "/repos/owner/repo/issues/48":
			response = map[string]any{"number": 48, "title": "Implement", "body": "Specification", "state": "open", "updated_at": "2026-09-07T00:00:00Z"}
		case "/repos/owner/repo":
			response = map[string]any{"default_branch": "main"}
		case "/repos/owner/repo/commits/main":
			response = map[string]any{"sha": publication.BaseSHA}
		case "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
			if !pushed {
				w.WriteHeader(404)
				return
			}
			response = map[string]any{"object": map[string]any{"sha": publication.HeadSHA}}
		case "/repos/owner/repo/pulls":
			if r.Method == "POST" {
				var payload struct {
					Body  string
					Draft bool
				}
				json.NewDecoder(r.Body).Decode(&payload)
				if payload.Draft != publication.Draft {
					t.Errorf("publication draft=%v, want %v", payload.Draft, publication.Draft)
				}
				writes++
				created = true
				body = payload.Body
				if !strings.Contains(body, "Closes owner/repo#48") {
					t.Errorf("publication omitted controller closing reference: %s", body)
				}
				response = map[string]any{"number": 91}
			} else {
				// A pre-existing closed PR whose branch was deleted is history.
				pulls := []any{map[string]any{"number": 76, "state": "closed", "body": "Earlier attempt", "head": map[string]any{"ref": publication.Branch, "sha": strings.Repeat("c", 40), "repo": map[string]any{"full_name": target.Repository}}, "base": map[string]any{"ref": "main"}}}
				if created {
					pulls = append(pulls, map[string]any{"number": 91, "state": "open", "body": body, "head": map[string]any{"ref": publication.Branch, "sha": publication.HeadSHA, "repo": map[string]any{"full_name": target.Repository}}, "base": map[string]any{"ref": "main"}})
				}
				response = pulls
			}
		case "/repos/owner/repo/labels/dirigent:watch":
			if !labelAvailable {
				w.WriteHeader(404)
				return
			}
			response = map[string]string{"name": "dirigent:watch"}
		case "/repos/owner/repo/labels":
			labelAvailable = true
			response = map[string]string{"name": "dirigent:watch"}
		case "/repos/owner/repo/issues/91/labels":
			if labelFailure {
				w.WriteHeader(503)
				return
			}
			var payload struct {
				Labels []string `json:"labels"`
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if r.Method != "POST" || len(payload.Labels) != 1 || payload.Labels[0] != "dirigent:watch" {
				t.Errorf("unexpected enrollment: %+v", payload)
			}
			watched = !labelResponseEmpty
			response = []any{}
			if watched {
				response = []any{map[string]string{"name": "dirigent:watch"}}
			}
		case "/repos/owner/repo/pulls/91":
			if r.Method == "PATCH" {
				var payload struct{ Body string }
				json.NewDecoder(r.Body).Decode(&payload)
				body = payload.Body
				response = map[string]any{"number": 91}
				break
			}
			labels := []any{}
			if watched {
				labels = append(labels, map[string]string{"name": "dirigent:watch"})
			}
			response = map[string]any{"title": publication.Title, "body": body, "labels": labels}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "scoped")
	snapshot, err := provider.ObserveIssueTarget(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	target.ObservedBaseline = snapshot.Baseline

	provider.Push = func(context.Context, string, string, workerapi.Publication, workerapi.EffectAuthorization) error {
		pushed = true
		return nil
	}
	checks := 0
	auth := workerapi.EffectAuthorization{Token: "scoped", Repository: target.Repository, Permission: "publication:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error {
		checks++
		if checks == 2 {
			return errors.New("revoked after push")
		}
		return nil
	}}
	if _, err := provider.Publish(context.Background(), target, publication, "intent-marker", auth); err == nil || !pushed || writes != 0 {
		t.Fatalf("revocation err=%v pushed=%v writes=%d", err, pushed, writes)
	}
	auth.Check = func(context.Context) error { return nil }
	if _, err := provider.Publish(context.Background(), target, publication, "intent-marker", auth); err == nil || !created || watched {
		t.Fatalf("label failure did not preserve partial publication: %v", err)
	}
	labelFailure = false
	linkIssue = 12
	if _, err := provider.Publish(context.Background(), target, publication, "intent-marker", auth); err == nil {
		t.Fatal("publication completed with the parent linked instead of the claimed issue")
	}
	linkIssue = 48
	if id, err := provider.Publish(context.Background(), target, publication, "intent-marker", auth); err != nil || id != "github-pr:91" {
		t.Fatalf("publish %s %v", id, err)
	}
	if !strings.Contains(body, "Earlier pull requests for this issue: #76 (closed).") {
		t.Fatalf("publication omitted the earlier pull request: %s", body)
	}
	if !strings.Contains(body, "Run `npm run fix`; see /fix/handler.go") || strings.Contains(body, "Fixes #12") || strings.Contains(body, "resolves other/repo#47") || !strings.Contains(body, ownedIssueMarker(target.Repository, number)) {
		t.Fatalf("agent chose closing relationships or lost marker: %s", body)
	}
	publication.Body = "Updated description without any issue reference"
	if _, err := provider.Publish(context.Background(), target, publication, "intent-marker", auth); err != nil {
		t.Fatal(err)
	}
	watched = false
	watched = true
	provider.RequireReady = true
	identity := workerv1.IssuePublication{Branch: publication.Branch, HeadSha: publication.HeadSHA, BaseRef: publication.BaseRef, Marker: "intent-marker"}
	labelResponseEmpty = true
	if _, err := provider.RecoverPublication(context.Background(), target, identity, auth); err == nil {
		t.Fatal("recovery completed without the watch label in the successful response")
	}
	labelResponseEmpty = false
	if recovered, err := provider.RecoverPublication(context.Background(), target, identity, auth); err != nil || recovered != 91 || writes != 1 {
		t.Fatalf("publication recovery=%d err=%v writes=%d", recovered, err, writes)
	}
	body = "Changed by a human\n" + body
	if recovered, err := provider.RecoverPublication(context.Background(), target, identity, auth); err != nil || recovered != 91 || !strings.HasPrefix(body, "Changed by a human") {
		t.Fatalf("recovery replaced human content: %d %v", recovered, err)
	}
}

func TestAutomaticIssueProviderRejectsRemovedReadyLabelBeforeWorkspaceOrPublication(t *testing.T) {
	number := int64(48)
	for _, label := range []string{"", "ready-for-agent", "Dirigent:ready"} {
		t.Run(label, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/repos/owner/repo/issues/48" {
					t.Errorf("unselected issue accessed %s", r.URL.Path)
				}
				json.NewEncoder(w).Encode(map[string]any{"number": 48, "state": "open", "labels": []any{map[string]string{"name": label}}})
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "scoped")
			provider.RequireReady = true
			target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}
			if _, err := provider.LoadIssue(context.Background(), target); err == nil {
				t.Fatal("selection check succeeded")
			} else {
				var ineligible *IssueIneligible
				if !errors.As(err, &ineligible) || !strings.Contains(ineligible.Reason, "label removed") {
					t.Fatalf("selection check: %v", err)
				}
			}
			if requests != 1 {
				t.Fatalf("unexpected requests: %d", requests)
			}
		})
	}
}

func TestAutomaticIssueProviderClassifiesClosedIssueAsIneligible(t *testing.T) {
	number := int64(48)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"number": 48, "state": "closed"})
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "scoped")
	provider.RequireReady = true
	_, err := provider.LoadIssue(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"})
	var ineligible *IssueIneligible
	if !errors.As(err, &ineligible) || ineligible.Reason != "closed" {
		t.Fatalf("closed issue classification: %v", err)
	}
}

func TestAutomaticIssueProviderRefreshesReadAuthorizationRejectedByGitHub(t *testing.T) {
	number := int64(48)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") == "Bearer stale" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 48, "state": "closed"})
	}))
	defer server.Close()
	stale := true
	source := testReadTokenSource{
		token: func(context.Context) (string, error) {
			if stale {
				return "stale", nil
			}
			return "fresh", nil
		},
		invalidate: func(token string) {
			if token != "stale" {
				t.Errorf("invalidated %q", token)
			}
			stale = false
		},
	}
	provider, _ := NewIssueProvider(server.URL, "stale")
	provider.TokenSource = source
	provider.RequireReady = true
	_, err := provider.LoadIssue(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"})
	var ineligible *IssueIneligible
	if !errors.As(err, &ineligible) || ineligible.Reason != "closed" || requests != 2 {
		t.Fatalf("result=%v requests=%d", err, requests)
	}
}

func TestAutomaticIssueProviderWaitsForGitHubDependenciesAndLoadsUnblockedIssue(t *testing.T) {
	for _, state := range []string{"open", "closed"} {
		t.Run(state, func(t *testing.T) {
			number := int64(48)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var response any
				switch r.URL.Path {
				case "/repos/owner/repo/issues/48":
					response = map[string]any{"number": 48, "state": "open", "title": "Implement", "updated_at": "2026-09-07T00:00:00Z", "labels": []any{map[string]string{"name": "dirigent:ready"}}}
				case "/repos/owner/repo/issues/47":
					response = map[string]any{"number": 47, "state": state, "state_reason": "completed"}
				case "/repos/owner/repo/issues/48/dependencies/blocked_by":
					if r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("page") != "1" {
						t.Error("dependency pagination not bounded")
					}
					response = []any{map[string]any{"number": 47, "state": state}}
				case "/repos/owner/repo":
					response = map[string]any{"default_branch": "main"}
				case "/repos/owner/repo/commits/main":
					response = map[string]any{"sha": strings.Repeat("a", 40)}
				case "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
					w.WriteHeader(404)
					return
				case "/repos/owner/repo/pulls":
					response = []any{}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "scoped")
			provider.RequireReady = true
			target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}
			snapshot, err := provider.LoadIssue(context.Background(), target)
			if err == nil {
				err = provider.CheckPrerequisites(context.Background(), target, snapshot.Body, &workerv1.TaskControl{DefaultBranch: "main"})
			}
			var blocked *IssueBlocked
			if state == "open" {
				if !errors.As(err, &blocked) || len(blocked.Numbers) != 1 || blocked.Numbers[0] != 47 {
					t.Fatalf("missing prerequisite: %v", err)
				}
			} else if err != nil || snapshot.Number != 48 {
				t.Fatalf("unblocked issue: %+v %v", snapshot, err)
			}
		})
	}
}

func issueLinkResponse(body, base, repository string, number int64) any {
	return map[string]any{"data": map[string]any{"repository": map[string]any{
		"defaultBranchRef": map[string]any{"name": "main"},
		"pullRequest": map[string]any{"number": 91, "baseRefName": base, "body": body,
			"closingIssuesReferences": map[string]any{"nodes": []any{map[string]any{"number": number, "repository": map[string]any{"nameWithOwner": repository}}}}},
	}}}
}

func TestSupervisedTargetObservationAllowsRecoveryBeforeEligibility(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/owner/repo/issues/48":
			fmt.Fprint(w, `{"number":48,"state":"closed","title":"Current issue","body":"Current body","updated_at":"2026-09-07T00:00:00Z"}`)
		case "/repos/owner/repo":
			fmt.Fprint(w, `{"default_branch":"main"}`)
		case "/repos/owner/repo/commits/main":
			fmt.Fprintf(w, `{"sha":%q}`, strings.Repeat("a", 40))
		default:
			t.Errorf("supervised preflight inspected publication before recovery: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	provider, err := NewIssueProvider(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	number := int64(48)
	target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}
	snapshot, err := provider.ObserveIssueTarget(context.Background(), target)
	if err != nil || snapshot.Baseline == "" || snapshot.BaseRef != "main" {
		t.Fatalf("cannot bind recovery claim: %+v %v", snapshot, err)
	}
	_, err = provider.LoadIssue(context.Background(), target)
	var ineligible *IssueIneligible
	if !errors.As(err, &ineligible) {
		t.Fatalf("fresh execution ignored issue closure: %v", err)
	}
}

func TestPublicationBranchHistoryAndConflicts(t *testing.T) {
	base, old, current := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	pull := func(number int64, state, sha string) map[string]any {
		return map[string]any{"number": number, "state": state, "body": "", "head": map[string]any{"ref": "dirigent/issue-48", "sha": sha, "repo": map[string]any{"full_name": "owner/repo"}}, "base": map[string]any{"ref": "main"}}
	}
	merged := func(pr map[string]any) map[string]any {
		pr["merged_at"] = "2026-09-20T00:00:00Z"
		return pr
	}
	fork := pull(80, "open", current)
	fork["head"].(map[string]any)["repo"] = map[string]any{"full_name": "someone/repo"}
	retargeted := pull(81, "open", current)
	retargeted["base"] = map[string]any{"ref": "release"}
	for _, test := range []struct {
		name     string
		branch   string
		pulls    []any
		conflict string
		earlier  []EarlierPullRequest
		pr       int64
	}{
		{name: "closed PR with deleted branch", pulls: []any{pull(76, "closed", old)}, earlier: []EarlierPullRequest{{Number: 76}}},
		{name: "merged PR with deleted branch", pulls: []any{merged(pull(70, "closed", old))}, earlier: []EarlierPullRequest{{Number: 70, Merged: true}}},
		{name: "closed PR with recreated branch", branch: current, pulls: []any{pull(76, "closed", old)}, earlier: []EarlierPullRequest{{Number: 76}}},
		{name: "new open PR beside closed history", branch: current, pulls: []any{pull(91, "open", current), pull(76, "closed", old)}, earlier: []EarlierPullRequest{{Number: 76}}, pr: 91},
		{name: "branch still at closed PR head", branch: old, pulls: []any{pull(76, "closed", old)}, conflict: "Branch dirigent/issue-48 still points at closed pull request #76; reopen #76 or delete the branch"},
		{name: "branch still at merged PR head", branch: old, pulls: []any{merged(pull(70, "closed", old))}, conflict: "Branch dirigent/issue-48 still points at merged pull request #70; delete the branch"},
		{name: "open fork PR", branch: current, pulls: []any{fork}, conflict: "Open pull request #80 publishes dirigent/issue-48 from another repository"},
		{name: "open PR with mismatched head", branch: current, pulls: []any{pull(82, "open", old)}, conflict: "Open pull request #82 does not match the current head of dirigent/issue-48"},
		{name: "open PR targeting another base", branch: current, pulls: []any{retargeted}, conflict: "Open pull request #81 for dirigent/issue-48 targets release instead of main"},
		{name: "several open PRs", branch: current, pulls: []any{pull(83, "open", current), pull(84, "open", current)}, conflict: "Branch dirigent/issue-48 has several open pull requests (#83, #84); close all but one"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var response any
				switch r.URL.Path {
				case "/repos/owner/repo/issues/48":
					response = map[string]any{"number": 48, "state": "open", "title": "Implement", "body": "Specification"}
				case "/repos/owner/repo":
					response = map[string]any{"default_branch": "main"}
				case "/repos/owner/repo/commits/main":
					response = map[string]any{"sha": base}
				case "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
					if test.branch == "" {
						w.WriteHeader(404)
						return
					}
					response = map[string]any{"object": map[string]any{"sha": test.branch}}
				case "/repos/owner/repo/pulls":
					if r.URL.Query().Get("head") != "owner:dirigent/issue-48" || r.URL.Query().Get("state") != "all" {
						t.Errorf("unexpected pull request query %s", r.URL.RawQuery)
					}
					response = test.pulls
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "scoped")
			number := int64(48)
			snapshot, err := provider.LoadIssue(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo", DefaultBranch: "main"})
			if test.conflict != "" {
				var conflict *PublicationConflict
				if !errors.As(err, &conflict) || !strings.Contains(conflict.Reason, test.conflict) {
					t.Fatalf("conflict = %v, want %q", err, test.conflict)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.PullRequestNumber != test.pr || fmt.Sprint(snapshot.EarlierPullRequests) != fmt.Sprint(test.earlier) || snapshot.BranchExists != (test.branch != "") {
				t.Fatalf("snapshot = %+v", snapshot)
			}
		})
	}
}

func TestRequestedRecoveryRetiresClosedPublicationOnlyWithoutItsBranch(t *testing.T) {
	closed, current := strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, test := range []struct {
		name, state, branch string
		recovered           int64
		conflict            string
	}{
		{name: "branch deleted", state: "closed"},
		{name: "branch recreated", state: "closed", branch: current},
		{name: "branch still at closed head", state: "closed", branch: closed, conflict: "still points at closed pull request #91; reopen #91"},
		{name: "reopened", state: "open", branch: closed, recovered: 91},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var response any
				switch r.URL.Path {
				case "/repos/owner/repo/pulls":
					response = []any{
						map[string]any{"number": 91, "state": test.state, "body": "Closes owner/repo#48", "head": map[string]any{"ref": "dirigent/issue-48", "sha": closed, "repo": map[string]any{"full_name": "owner/repo"}}},
						map[string]any{"number": 76, "state": "closed", "body": "legacy", "head": map[string]any{"ref": "dirigent/issue-48", "sha": strings.Repeat("e", 40), "repo": map[string]any{"full_name": "owner/repo"}}},
					}
				case "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
					if test.branch == "" {
						w.WriteHeader(404)
						return
					}
					response = map[string]any{"object": map[string]any{"sha": test.branch}}
				case "/repos/owner/repo/labels/dirigent:watch":
					response = map[string]string{"name": "dirigent:watch"}
				case "/repos/owner/repo/issues/91/labels":
					response = []any{map[string]string{"name": "dirigent:watch"}}
				case "/graphql":
					response = issueLinkResponse("Closes owner/repo#48", "main", "owner/repo", 48)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "scoped")
			number, published := int64(48), int64(91)
			target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}
			identity := workerv1.IssuePublication{Branch: "dirigent/issue-48", HeadSha: closed, BaseRef: "main", Marker: "intent-marker", State: "published", PullRequestNumber: &published}
			auth := workerapi.EffectAuthorization{Token: "scoped", Repository: "owner/repo", Permission: "publication:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
			recovered, err := provider.RecoverPublication(context.Background(), target, identity, auth)
			if test.conflict != "" {
				var conflict *PublicationConflict
				if !errors.As(err, &conflict) || !strings.Contains(conflict.Reason, test.conflict) {
					t.Fatalf("conflict = %v, want %q", err, test.conflict)
				}
				return
			}
			if err != nil || recovered != test.recovered {
				t.Fatalf("recovered=%d err=%v", recovered, err)
			}
		})
	}
}
