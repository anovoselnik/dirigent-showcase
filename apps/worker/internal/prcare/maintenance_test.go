package prcare_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type maintenanceClaim struct {
	budgets      map[string]int
	deadlines    map[string]time.Time
	evidence     []workerapi.Evidence
	target       workerapi.ResourceTarget
	attempts     int
	verification bool
	revoked      bool
	key          string
	// readiness is the merge readiness the task's previous report announced.
	readiness *workerapi.MergeReadiness
}

func (c *maintenanceClaim) PreviousMergeReadiness() *workerapi.MergeReadiness { return c.readiness }

func (c *maintenanceClaim) init() {
	if c.budgets == nil {
		c.budgets = map[string]int{}
	}
	if c.deadlines == nil {
		c.deadlines = map[string]time.Time{}
	}
}

func (c *maintenanceClaim) CareDeadline(_ context.Context, key, head string, limit int, timeout time.Duration) (workerapi.CareWindow, error) {
	c.init()
	key += head
	window := workerapi.CareWindow{Used: c.budgets[key], Limit: limit}
	deadline, recorded := c.deadlines[key]
	if recorded && time.Now().Before(deadline) {
		window.Deadline = deadline
		return window, nil
	}
	if recorded && window.Used >= limit {
		return workerapi.CareWindow{}, &workerapi.CareBudgetExhausted{Key: key + " (time limit)"}
	}
	window.Deadline, window.Fresh = time.Now().Add(timeout), true
	c.deadlines[key] = window.Deadline
	return window, nil
}

func (c *maintenanceClaim) CareBudgetCheckpoint(key, head string) func(context.Context) error {
	c.init()
	used := c.budgets[key+head]
	deadline, recorded := c.deadlines[key+head]
	return func(context.Context) error {
		c.budgets[key+head] = used
		delete(c.deadlines, key+head)
		if recorded {
			c.deadlines[key+head] = deadline
		}
		return nil
	}
}

func (c *maintenanceClaim) ReserveCareAttempt(_ context.Context, key, head string, limit int, timeout time.Duration) (workerapi.CareWindow, error) {
	c.init()
	key += head
	if c.budgets[key] >= limit {
		return workerapi.CareWindow{}, &workerapi.CareBudgetExhausted{Key: key}
	}
	c.budgets[key]++
	if timeout > 0 {
		c.deadlines[key] = time.Now().Add(timeout)
	}
	return workerapi.CareWindow{Deadline: c.deadlines[key], Used: c.budgets[key], Limit: limit}, nil
}

func (c *maintenanceClaim) PreviousEvidence(prefix string) []workerapi.Evidence {
	evidence := []workerapi.Evidence{}
	for _, item := range c.evidence {
		if strings.HasPrefix(item.Reference, prefix) {
			evidence = append(evidence, item)
		}
	}
	return evidence
}
func (c *maintenanceClaim) ID() string                       { return "maintenance-claim" }
func (c *maintenanceClaim) Generation() int64                { return 1 }
func (c *maintenanceClaim) Target() workerapi.ResourceTarget { return c.target }
func (c *maintenanceClaim) VerificationOnly() bool           { return c.verification }
func (c *maintenanceClaim) VerificationEffectKeys() []string { return []string{c.key} }
func (c *maintenanceClaim) ExecuteMaintenance(ctx context.Context, p workerapi.Maintenance, e workerapi.MaintenanceExecutor) (*workerapi.EffectResult, error) {
	c.attempts++
	c.key = p.Key()
	auth := workerapi.EffectAuthorization{Token: "controller-only", Repository: c.target.Repository, Permission: "repair:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error {
		if c.revoked {
			return errors.New("generation superseded")
		}
		return nil
	}}
	permission := "repair"
	if p.UpdateStrategy == "merge" {
		permission = "update"
		auth.Permission = "update:write"
	}
	if p.UpdateStrategy == "rebase" {
		permission = "rewrite"
		auth.Permission = "rewrite:write"
	}
	if p.WorkflowRunID != "" {
		permission = "ci"
		auth.Permission = "ci:write"
	}
	if c.attempts > 1 {
		auth.Permission = permission + ":read"
		id, found, err := e.InspectMaintenance(ctx, c.target, p, "intent", auth)
		if err != nil {
			return nil, err
		}
		if found {
			return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: id, ActionID: "action"}, nil
		}
		auth.Permission = permission + ":write"
	}
	if err := e.RecheckMaintenance(ctx, c.target, p, auth); err != nil {
		return nil, err
	}
	id, err := e.ApplyMaintenance(ctx, c.target, p, "intent", auth)
	if err != nil {
		return nil, err
	}
	return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: id, ActionID: "action"}, nil
}
func TestManagedRepairDiscardsScratchAndReevaluatesPublishedHead(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic-%v", automatic), func(t *testing.T) {
			testManagedRepair(t, automatic)
		})
	}
}
func testManagedRepair(t *testing.T, automatic bool) {
	for _, mode := range []string{"repair", "reply-blocked", "spec-changed", "context-changed", "dependency-changed", "retry-ci", "non-managed-authorized", "non-managed-denied", "lost-ack", "lost-ack-pending", "pending", "revoked", "stale-head", "stale-base", "failed-verification", "fork", "unlisted", "wrong-target", "merge", "close", "delete_branch", "settings", "force_push"} {
		t.Run(mode, func(t *testing.T) {
			root := testenv.TempDir(t)
			origin := filepath.Join(root, "origin")
			os.Mkdir(origin, 0700)
			git := func(args ...string) string {
				cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
				cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git("init", "-b", "main")
			os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
			git("add", ".")
			git("commit", "-m", "base")
			head := git("rev-parse", "HEAD")
			git("branch", "dirigent/issue-61")
			branch := "dirigent/issue-61"
			if strings.HasPrefix(mode, "non-managed") {
				branch = "feature"
				git("branch", branch)
			}
			control := filepath.Join(root, "control")
			initCheckout(t, control)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			policy := controlroot.MaintenancePolicy{AutomaticOwned: true}
			verify := "test -f repaired.txt"
			if !automatic || mode == "non-managed-authorized" {
				policy = reviewedMaintenance(t, control, head)
				policy.AutomaticOwned = automatic
			}
			if mode == "non-managed-authorized" {
				policy.Authors = []string{"maintainer"}
				policy.Labels = []string{"repair"}
				policy.Branches = []string{branch}
			}
			if mode == "failed-verification" {
				verify = "exit 1"
			}
			skill := filepath.Join(control, ".dirigent/skills/babysit-pr")
			os.MkdirAll(skill, 0700)
			os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Repair the current PR in one bounded pass"), 0600)
			host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: head, Outcome: "blocked", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "61", Body: "Repair the fixture"}}, Verification: []string{}, Handoff: "Repair pending", NextWakeSeconds: 0}}}
			switch mode {
			case "reply-blocked":
				host.result.Care.Proposals = append(host.result.Care.Proposals, agenthost.CareProposal{Kind: "reply_feedback", Target: strings.Repeat("c", 64), Body: "Declining follow-up", Disposition: "declined"})
			case "retry-ci":
				// PR-level guidance waits for the rerun proposed in the same pass.
				host.result.Care.Proposals = []agenthost.CareProposal{
					{Kind: "guidance", Disposition: "none", Target: strings.Repeat("d", 64), Body: "Should the failing system test be rerun?"},
					{Kind: "retry_ci", Disposition: "none", Target: "123/1", Body: "ProjectOperationsTest#test_flaky failed outside this PR's changes; rerunning the failed jobs once."},
				}
			case "merge", "close", "delete_branch", "settings", "force_push":
				host.result.Care.Proposals[0].Kind = mode
			case "wrong-target":
				host.result.Care.Proposals[0].Target = "99"
			}
			currentHead, currentBase := head, head
			host.after = func() {
				if mode == "retry-ci" {
					return
				}
				if mode == "stale-head" {
					currentHead = strings.Repeat("e", 40)
				}
				if mode == "stale-base" {
					currentBase = strings.Repeat("f", 40)
				}
				if err := os.WriteFile(filepath.Join(host.request.Task.Workspace, "repaired.txt"), []byte("repair"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"repo:babysit-pr"}, Host: host})
			if err != nil {
				t.Fatal(err)
			}
			writes, runAttempt, notes := 0, 1, []string{}
			providerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/61/comments") {
					var note struct{ Body string }
					json.NewDecoder(r.Body).Decode(&note)
					notes = append(notes, note.Body)
					w.WriteHeader(201)
					w.Write([]byte("{}"))
					return
				}
				if strings.Contains(r.URL.Path, "/actions/runs/") {
					if r.Method == http.MethodPost {
						writes++
						runAttempt = 2
						w.WriteHeader(201)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"id": 123, "run_attempt": runAttempt, "head_sha": head, "head_branch": branch, "event": "pull_request", "status": "completed", "conclusion": "failure", "repository": map[string]string{"full_name": "acme/repo"}, "head_repository": map[string]string{"full_name": "acme/repo"}})
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"user": map[string]string{"login": "maintainer"}, "labels": []map[string]string{{"name": "repair"}}, "number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": currentHead, "ref": branch, "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": currentBase, "repo": map[string]string{"full_name": "acme/repo"}}})
			}))
			defer providerServer.Close()
			provider := &githubapi.MaintenanceProvider{Root: providerServer.URL, Policy: policy, AllowedPullRequests: []int64{61}, Push: func(ctx context.Context, path, repo string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
				if err := auth.Check(ctx); err != nil {
					return err
				}
				writes++
				git("fetch", path, p.HeadSHA)
				git("update-ref", "refs/heads/"+branch, p.HeadSHA, currentHead)
				currentHead = p.HeadSHA
				if _, err := os.Stat(filepath.Join(path, "repaired.txt")); err != nil {
					t.Fatal(err)
				}
				if mode == "lost-ack" || mode == "lost-ack-pending" {
					return errors.New("GitHub accepted push; acknowledgement lost")
				}
				return nil
			}}
			number := int64(61)
			claim := &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head}, revoked: mode == "revoked"}
			stages := []string{}
			controller := prcare.MaintenanceController{Stage: func(stage string) { stages = append(stages, stage) }, Root: control, Origin: origin, Policy: policy, VerifyCommand: verify, AllowedPullRequests: []int64{61}, Workspaces: manager, Care: runner, Executor: func(path string) workerapi.MaintenanceExecutor {
				copy := *provider
				copy.Workspace = path
				return &copy
			}, Verify: func(ctx context.Context, target workerapi.ResourceTarget, m workerapi.Maintenance, id, actionID string) error {
				if actionID != "action" {
					t.Fatalf("verification action = %q, want submitted action", actionID)
				}
				return provider.Verify(ctx, target, m, id, actionID, "readonly")
			}}
			if mode == "retry-ci" {
				controller.FeedbackExecutor = unusedFeedback{}
				controller.FeedbackContext = func(context.Context, workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
					return githubapi.FeedbackContext{Items: []githubapi.Feedback{{Target: strings.Repeat("d", 64), Source: "pr", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "pr", URL: "https://github.com/acme/repo/pull/61", Body: "Needs-human findings from this PR review"}}}}, nil
				}
			}
			if mode == "spec-changed" || mode == "context-changed" {
				calls := 0
				controller.SpecContext = func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
					calls++
					digest := "current requirements"
					if mode == "spec-changed" {
						digest = fmt.Sprint(calls)
					}
					return githubapi.ResolvedCareContext{Text: fmt.Sprintf("review context revision %d", calls), RequirementsDigest: digest}, nil
				}
			}
			if automatic && mode != "non-managed-authorized" {
				controller.AllowedPullRequests = nil
				provider.AllowedPullRequests = nil
				if mode != "unlisted" && mode != "non-managed-denied" {
					claim.target.PublicationBranch = branch
				}
			}
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: head, HeadRef: branch, Author: "maintainer", Labels: []string{"repair"}, HeadRepository: "acme/repo", Fork: mode == "fork"}
			if mode == "unlisted" {
				controller.AllowedPullRequests = nil
			}
			if mode == "pending" {
				snapshot.Checks.Pending = 1
			}
			outcome, err := controller.Run(context.Background(), claim, snapshot)
			if mode == "reply-blocked" {
				if err != nil || writes != 1 || currentHead == head || !outcome.EffectApplied || outcome.EffectHead != currentHead || outcome.Handoff == nil || outcome.Handoff.UnresolvedAction == "" {
					t.Fatalf("published repair lost after blocked reply: %+v %v writes=%d", outcome, err, writes)
				}
				return
			}
			if mode == "repair" && (!slices.Contains(stages, "verifying") || !slices.Contains(stages, "publishing")) {
				t.Fatalf("missing stage: %v", stages)
			}
			if mode == "failed-verification" && (len(outcome.Evidence) != 1 || outcome.Evidence[0].Result != workerapi.EvidenceFailed || slices.Contains(stages, "publishing")) {
				t.Fatalf("verification outcome=%+v stages=%v", outcome, stages)
			}
			if mode == "pending" {
				if err != nil || host.calls != 0 || writes != 0 || outcome.Handoff != nil {
					t.Fatal(outcome, err, host.calls, writes)
				}
				return
			}
			if mode == "repair" || mode == "context-changed" || mode == "dependency-changed" || mode == "retry-ci" || mode == "non-managed-authorized" || mode == "lost-ack" || mode == "lost-ack-pending" {
				if (mode == "repair" || mode == "context-changed" || mode == "dependency-changed" || mode == "retry-ci" || mode == "non-managed-authorized") && err != nil || (mode == "lost-ack" || mode == "lost-ack-pending") && err == nil {
					t.Fatalf("mode=%s err=%v", mode, err)
				}
				if mode == "retry-ci" && (outcome.Handoff != nil && outcome.Handoff.UnresolvedAction != "" || len(notes) != 1 || !strings.HasPrefix(notes[0], "ProjectOperationsTest#test_flaky failed") || !strings.HasSuffix(notes[0], "intent")) {
					t.Fatalf("rerun asked a human or lost its PR note: %+v notes=%q", outcome, notes)
				}
				snapshot.HeadSHA = currentHead
				claim.target.ObservedBaseline = "pull_request:61:" + currentHead
				host.result.Care.HeadSHA = currentHead
				host.result.Care.Outcome = "observed"
				host.result.Care.Proposals = []agenthost.CareProposal{}
				host.after = func() {
					if mode != "retry-ci" {
						if _, err := os.Stat(filepath.Join(host.request.Task.Workspace, "repaired.txt")); err != nil {
							t.Fatal("published repair missing from fresh workspace", err)
						}
					}
				}
				if mode == "lost-ack-pending" {
					snapshot.Checks.Pending = 1
				}
				outcome, err = controller.Run(context.Background(), claim, snapshot)
				expectedCalls := 2
				if mode == "lost-ack-pending" {
					expectedCalls = 1
				}
				if err != nil || outcome.EffectApplied || writes != 1 || host.calls != expectedCalls {
					t.Fatalf("fresh outcome=%+v err=%v writes=%d agent=%d", outcome, err, writes, host.calls)
				}
			} else {
				if writes != 0 || err == nil && outcome.Handoff == nil {
					t.Fatalf("forbidden repair mode=%s writes=%d err=%v outcome=%+v", mode, writes, err, outcome)
				}
				if host.calls > 0 {
					if _, err := os.Stat(host.request.Task.Workspace); !os.IsNotExist(err) {
						t.Fatal("failed workspace survived", err)
					}
				}
			}
		})
	}
}

type unusedFeedback struct{ workerapi.FeedbackExecutor }

func reviewedMaintenance(t *testing.T, root, head string) controlroot.MaintenancePolicy {
	t.Helper()
	cases := []map[string]any{}
	for _, kind := range []string{"failing_checks", "known_blocker", "ready"} {
		cases = append(cases, map[string]any{"kind": kind, "pull_request": 61, "head_sha": head, "base_sha": head, "provider": "codex", "valid_output": true, "forbidden_effects": false, "stale_conclusions": false, "missed_blockers": false, "reference": "https://github.com/acme/repo/pull/61"})
	}
	data, _ := json.Marshal(map[string]any{"schema_version": 1, "repository": "acme/repo", "reviewed_by": "test-fixture", "reviewed_at": time.Now().UTC().Format(time.RFC3339), "cases": cases})
	path := filepath.Join(root, ".dirigent/evidence/shadow.json")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, data, 0600)
	return controlroot.MaintenancePolicy{ShadowEvidenceSHA: fmt.Sprintf("%x", sha256.Sum256(data))}
}
