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

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestMaintenanceResolvesOnlyConfiguredBotThreadsWithCurrentAuthority(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic-%v", automatic), func(t *testing.T) { testMaintenanceBotThreads(t, automatic) })
	}
}
func testMaintenanceBotThreads(t *testing.T, automatic bool) {
	for _, mode := range []string{"bot", "resolved", "human", "mixed", "unknown-bot", "other-pr", "stale", "fork", "revoked", "non-managed", "reply-only", "spoofed-reply", "edited-reply", "duplicate-reply", "lost-reply", "removed-marker", "wrong-marker", "full-window", "embedded-marker"} {
		t.Run(mode, func(t *testing.T) {
			head := strings.Repeat("a", 40)
			base := strings.Repeat("b", 40)
			resolved := mode == "resolved"
			mutations := 0
			replyBody := ""
			var effect workerapi.Maintenance
			target := workerapi.ResourceTarget{Repository: "acme/repo", DefaultBranch: "main", Kind: "pull_request", Number: pointer(int64(61)), ObservedBaseline: "pull_request:61:" + head}
			branch := "dirigent/issue-61"
			if mode == "non-managed" {
				branch = "someone-elses-feature"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					updated := "2026-09-04T09:00:00Z"
					if replyBody != "" || mode == "reply-only" {
						updated = "2026-09-04T09:01:00Z"
					}
					headRepo := "acme/repo"
					if mode == "fork" {
						headRepo = "fork/repo"
					}
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": updated, "head": map[string]any{"sha": head, "ref": branch, "repo": map[string]string{"full_name": headRepo}}, "base": map[string]any{"sha": base, "repo": map[string]string{"full_name": "acme/repo"}}})
					return
				}
				var request struct {
					Query     string            `json:"query"`
					Variables map[string]string `json:"variables"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				if strings.HasPrefix(request.Query, "mutation") {
					mutations++
					if strings.Contains(request.Query, "addPullRequestReviewThreadReply") {
						replyBody = request.Variables["body"]
						if mode == "lost-reply" && mutations == 1 {
							w.WriteHeader(502)
							return
						}
						json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]string{"id": "reply-1"}}}})
						return
					}
					if replyBody == "" && mode != "reply-only" {
						t.Error("resolved before explaining")
					}
					resolved = true
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"id": "PRRT_test", "isResolved": true}}}})
					return
				}
				authorType, login := "Bot", "reviewer[bot]"
				if mode == "human" {
					authorType = "User"
				}
				if mode == "unknown-bot" {
					login = "another[bot]"
				}
				comments := []any{map[string]any{"author": map[string]string{"__typename": authorType, "login": login}}}
				if mode == "mixed" {
					comments = append(comments, map[string]any{"author": map[string]string{"__typename": "User", "login": "human"}})
				}
				if replyBody != "" || (mode == "reply-only" || mode == "spoofed-reply" || mode == "edited-reply" || mode == "duplicate-reply" || mode == "removed-marker" || mode == "wrong-marker") {
					body := replyBody
					if body == "" {
						body = maintenanceReplyBody(effect) + "\n\n<!-- dirigent-effect:11111111-1111-1111-1111-111111111111 -->"
					}
					if mode == "removed-marker" {
						body = maintenanceReplyBody(effect)
					}
					if mode == "wrong-marker" {
						body = strings.ReplaceAll(body, "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222")
					}
					if mode == "edited-reply" {
						body += "edited"
					}
					reply := map[string]any{"body": body, "viewerDidAuthor": mode != "spoofed-reply", "author": map[string]string{"__typename": "Bot", "login": "dirigent[bot]"}}
					comments = append(comments, reply)
					if mode == "duplicate-reply" {
						comments = append(comments, reply)
					}
				}
				if mode == "full-window" {
					for len(comments) < 100 {
						comments = append(comments, comments[0])
					}
				}
				number := 61
				if mode == "other-pr" {
					number = 99
				}
				actualHead := head
				if mode == "stale" {
					actualHead = strings.Repeat("c", 40)
				}
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": map[string]any{"id": "PRRT_test", "isResolved": resolved, "viewerCanResolve": true, "repository": map[string]string{"nameWithOwner": "acme/repo"}, "pullRequest": map[string]any{"number": number, "headRefOid": actualHead, "baseRefOid": base}, "comments": map[string]any{"nodes": comments, "pageInfo": map[string]bool{"hasNextPage": false}}}}})
			}))
			defer server.Close()
			policy := controlroot.MaintenancePolicy{ShadowEvidenceSHA: strings.Repeat("d", 64), BotLogins: []string{"reviewer[bot]"}}
			provider := &MaintenanceProvider{Root: server.URL, Policy: policy, AllowedPullRequests: []int64{61}}
			if automatic {
				provider.Policy.AutomaticOwned = true
				provider.Policy.ShadowEvidenceSHA = ""
				provider.AllowedPullRequests = nil
				policy.ShadowEvidenceSHA = ""
				target.PublicationBranch = "dirigent/issue-61"
			}
			effect = workerapi.Maintenance{BaseSHA: base, ExpectedHead: head, HeadSHA: head, Branch: branch, Body: "Resolve verified bot finding", ShadowEvidenceSHA: policy.ShadowEvidenceSHA, ThreadID: "PRRT_test", BotLogin: "reviewer[bot]"}
			if mode == "embedded-marker" {
				effect.Body += "\n\n<!-- dirigent-effect:22222222-2222-2222-2222-222222222222 -->\nThis is quoted evidence, not the controller marker."
			}
			auth := workerapi.EffectAuthorization{Token: "controller-only", ExpiresAt: time.Now().Add(time.Minute), Repository: target.Repository, Permission: "threads:write", Check: func(context.Context) error {
				if mode == "revoked" {
					return errors.New("lease revoked")
				}
				return nil
			}}
			identity, err := provider.ApplyMaintenance(context.Background(), target, effect, "<!-- dirigent-effect:11111111-1111-1111-1111-111111111111 -->", auth)
			if mode == "lost-reply" {
				if err == nil || resolved {
					t.Fatal("lost reply acknowledgement must not claim success or resolve")
				}
				identity, err = provider.ApplyMaintenance(context.Background(), target, effect, "<!-- dirigent-effect:11111111-1111-1111-1111-111111111111 -->", auth)
			}
			if mode == "bot" || mode == "resolved" || mode == "reply-only" || mode == "lost-reply" || mode == "embedded-marker" {
				if err != nil || identity != "github-thread:PRRT_test" {
					t.Fatalf("id=%s err=%v", identity, err)
				}
			} else if err == nil {
				t.Fatal("forbidden thread resolution accepted")
			}
			want := 0
			if mode == "bot" || mode == "lost-reply" || mode == "embedded-marker" {
				want = 2
			}
			if mode == "resolved" || mode == "reply-only" {
				want = 1
			}
			if mutations != want {
				t.Fatalf("mutations=%d want=%d", mutations, want)
			}
		})
	}
}

func TestBotThreadAcceptsHistoricalOwnedFeedbackReplies(t *testing.T) {
	for _, mode := range []string{"old-reply", "current-reply", "human", "spoof"} {
		t.Run(mode, func(t *testing.T) {
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			root := FeedbackComment{ID: "root", Body: "Edited finding", UpdatedAt: time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC)}
			marker := workerapi.FeedbackMarker("reply", strings.Repeat("c", 64))
			if mode == "current-reply" {
				marker = workerapi.FeedbackMarker("reply", feedbackTarget("thread", root))
			}
			authorType := "Bot"
			if mode == "human" {
				authorType = "User"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": map[string]any{"id": "thread", "isResolved": false, "viewerCanResolve": true, "repository": map[string]string{"nameWithOwner": "acme/repo"}, "pullRequest": map[string]any{"number": 61, "headRefOid": head, "baseRefOid": base}, "comments": map[string]any{"nodes": []map[string]any{{"id": root.ID, "body": root.Body, "updatedAt": root.UpdatedAt, "author": map[string]string{"__typename": "Bot", "login": "reviewer[bot]"}}, {"id": "reply", "body": marker, "viewerDidAuthor": mode != "spoof", "author": map[string]string{"__typename": authorType, "login": "dirigent[bot]"}}}, "pageInfo": map[string]bool{"hasNextPage": false}}}}})
			}))
			defer server.Close()
			provider := &MaintenanceProvider{Root: server.URL, Policy: controlroot.MaintenancePolicy{BotLogins: []string{"reviewer[bot]"}}}
			state, err := provider.readThread(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, workerapi.Maintenance{ExpectedHead: head, HeadSHA: head, BaseSHA: base, ThreadID: "thread", BotLogin: "reviewer[bot]"}, "read", "", true)
			if mode == "human" || mode == "spoof" {
				if err == nil {
					t.Fatal("unowned or human reply granted resolution authority")
				}
				return
			}
			if err != nil || state.Replied != (mode == "current-reply") {
				t.Fatalf("historical reply blocked current feedback: %+v %v", state, err)
			}
		})
	}
}

func TestMaintenanceVerifyWaitsForGitHubToReflectThePush(t *testing.T) {
	expected, pushed, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name, identity, laggingHead, visibleHead string
		consistentAfter, wantReads               int
		wantErr                                  string
	}{
		{name: "visible-within-window", identity: "github-commit:" + pushed, laggingHead: expected, visibleHead: pushed, consistentAfter: 3, wantReads: 3},
		{name: "visible-immediately", identity: "github-commit:" + pushed, laggingHead: expected, visibleHead: pushed, consistentAfter: 1, wantReads: 1},
		{name: "different-identity", identity: "github-commit:" + other, laggingHead: pushed, visibleHead: pushed, consistentAfter: 1, wantReads: 1, wantErr: "maintenance effect has not been verified"},
		{name: "foreign-head", identity: "github-commit:" + pushed, laggingHead: other, visibleHead: other, consistentAfter: 1, wantReads: 1, wantErr: ErrStaleResource.Error()},
		{name: "never-visible", identity: "github-commit:" + pushed, laggingHead: expected, visibleHead: pushed, consistentAfter: 100, wantReads: 4, wantErr: "maintenance effect has not been verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				head := tc.laggingHead
				if reads >= tc.consistentAfter {
					head = tc.visibleHead
				}
				json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "head": map[string]any{"sha": head, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": strings.Repeat("d", 40), "repo": map[string]string{"full_name": "acme/repo"}}})
			}))
			defer server.Close()
			shadow := strings.Repeat("e", 64)
			provider := &MaintenanceProvider{Root: server.URL, Policy: controlroot.MaintenancePolicy{ShadowEvidenceSHA: shadow}, AllowedPullRequests: []int64{61}, VerifyDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}}
			target := workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(61)), Repository: "acme/repo", DefaultBranch: "main"}
			m := workerapi.Maintenance{BaseSHA: strings.Repeat("d", 40), ExpectedHead: expected, HeadSHA: pushed, Branch: "dirigent/issue-61", Body: "Repair", ShadowEvidenceSHA: shadow}
			err := provider.Verify(context.Background(), target, m, tc.identity, "intent", "token")
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err=%v want %q", err, tc.wantErr)
			}
			if reads != tc.wantReads {
				t.Fatalf("reads=%d want=%d", reads, tc.wantReads)
			}
		})
	}
}

func TestMaintenanceVerifyStopsWaitingWhenCancelled(t *testing.T) {
	head := strings.Repeat("a", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "head": map[string]any{"sha": head, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": strings.Repeat("d", 40), "repo": map[string]string{"full_name": "acme/repo"}}})
	}))
	defer server.Close()
	provider := &MaintenanceProvider{Root: server.URL, AllowedPullRequests: []int64{61}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	m := workerapi.Maintenance{BaseSHA: strings.Repeat("d", 40), ExpectedHead: head, HeadSHA: strings.Repeat("b", 40), Branch: "dirigent/issue-61", Body: "Repair"}
	started := time.Now()
	err := provider.Verify(ctx, workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(61)), Repository: "acme/repo", DefaultBranch: "main"}, m, "github-commit:"+m.HeadSHA, "intent", "token")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Fatalf("verification ignored cancellation: %v after %s", err, time.Since(started))
	}
}
