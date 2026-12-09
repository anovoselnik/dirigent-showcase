package main

// Separate engine processes exercise the production scheduler, Rails HTTP
// contract, issue reconciler, care runner and Git workspaces. Only GitHub and
// the agent are deterministic external adapters.
import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type ownershipProvider struct {
	*githubapi.IssueProvider
	t                  *testing.T
	root, shared, base string
}

func (p *ownershipProvider) Run(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	kind := "issue"
	if request.Mode == "care" {
		kind = "pr"
	}
	if err := os.WriteFile(filepath.Join(p.shared, kind+"-agent"), []byte("started"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	if kind == "pr" && os.Getenv("OWNERSHIP_CARE_MATRIX") != "" && strings.Contains(request.Task.Workspace, "843") {
		if os.Getenv("OWNERSHIP_UPDATE_MATRIX") != "" {
			return p.runInterruptedUpdate(ctx, request)
		}
		return p.runInterruptedCare(ctx, request)
	}
	if strings.Contains(request.Task.Workspace, "issue-844") {
		os.WriteFile(filepath.Join(p.shared, "second-issue-agent"), nil, 0600)
		f, _ := os.OpenFile(filepath.Join(p.shared, "execution-order"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		fmt.Fprintln(f, "second")
		f.Close()
		return agenthost.Result{SchemaVersion: 2, Summary: "Analyzed next eligible issue", Findings: []string{}, Blockers: []string{"Needs a product decision"}, ProposePublication: false}, nil
	}
	if kind == "pr" {
		head, err := exec.Command("git", "-C", request.Task.Workspace, "rev-parse", "HEAD").Output()
		if err != nil {
			return agenthost.Result{}, err
		}
		if _, err := os.Stat(filepath.Join(request.Task.Workspace, "implemented.txt")); err == nil {
			os.WriteFile(filepath.Join(p.shared, "published-pr-agent"), []byte("started"), 0600)
		}
		return agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: strings.TrimSpace(string(head)), BaseSHA: p.base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{}, Verification: []string{}, Handoff: "Waiting for human review"}}, nil
	}
	if os.Getenv("OWNERSHIP_MATRIX") != "" {
		return p.runInterruptedIssue(ctx, request)
	}
	cmd := exec.Command("sh", "-c", `echo $$ > "$1"; while ! test -f "$2"; do sleep 0.02; done`, "sh", filepath.Join(p.shared, "agent-pid"), filepath.Join(p.shared, "allow-issue"))
	if err := taskprocess.Run(ctx, cmd); err != nil {
		return agenthost.Result{}, err
	}
	if err := os.WriteFile(filepath.Join(request.Task.Workspace, "implemented.txt"), []byte("implemented"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	return agenthost.Result{SchemaVersion: 2, Summary: "Implemented", Description: agenthost.ImplementationDescription{Title: "Implement issue", Why: "The issue requests a feature.", Changes: []string{"Implement the feature.", "Keep the feature available in the published branch."}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{}, ProposePublication: true}, nil
}

type ownershipTransport struct {
	target     *url.URL
	underlying http.RoundTripper
}

func (t ownershipTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "api.github.com" {
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Scheme = t.target.Scheme
		u.Host = t.target.Host
		clone.URL = &u
		r = clone
	}
	// Simulate an accepted final report whose response is lost, then repeat it
	// through the real Rails endpoint. The worker receives the network failure.
	shared := os.Getenv("OWNERSHIP_SHARED")
	if strings.HasSuffix(r.URL.Path, "/controller-authorization") {
		count, err := os.OpenFile(filepath.Join(shared, "controller-tokens"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		fmt.Fprintln(count, "token")
		count.Close()
	}
	var issueReport []byte
	if strings.HasSuffix(r.URL.Path, "/task-reports") {
		issueReport, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(issueReport))
	}
	publicationReported := bytes.Contains(issueReport, []byte(`"state":"published"`))
	if publicationReported && os.Getenv("OWNERSHIP_MATRIX") == "" {
		if _, err := os.Stat(filepath.Join(shared, "lost-report")); os.IsNotExist(err) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			for range 2 {
				clone := r.Clone(r.Context())
				clone.Body = io.NopCloser(bytes.NewReader(body))
				response, err := t.underlying.RoundTrip(clone)
				if err != nil {
					return nil, err
				}
				data, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 200 {
					return nil, fmt.Errorf("report replay: %d %s", response.StatusCode, data)
				}
			}
			os.WriteFile(filepath.Join(shared, "lost-report"), body, 0600)
			return nil, fmt.Errorf("injected lost report response")
		}
	}
	response, err := t.underlying.RoundTrip(r)
	if err == nil && strings.HasSuffix(r.URL.Path, "/tasks") && response.StatusCode == 200 {
		os.WriteFile(filepath.Join(shared, "selection-observed"), nil, 0600)
	}
	phase, _ := os.ReadFile(filepath.Join(shared, "phase"))
	if err == nil && string(phase) == "acknowledgment" && publicationReported && response.StatusCode == 200 {
		response.Body.Close()
		os.WriteFile(filepath.Join(shared, "phase-entered"), []byte(strconv.Itoa(os.Getpid())), 0600)
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return response, err
}

func TestOwnershipEngineProcess(t *testing.T) {
	if os.Getenv("OWNERSHIP_CHILD") == "" {
		t.Skip("spawned by real Rails ownership seam")
	}
	useMachineLogins(t, &memoryMachineLogins{logins: map[string]string{os.Getenv("WORKER_V1_BASE_URL"): os.Getenv("WORKER_V1_MACHINE_LOGIN")}})
	shared := os.Getenv("OWNERSHIP_SHARED")
	provider := &ownershipProvider{t: t, root: os.Getenv("OWNERSHIP_ORIGIN"), shared: shared, base: os.Getenv("OWNERSHIP_BASE")}
	if data, err := os.ReadFile(filepath.Join(shared, "current-base")); err == nil {
		provider.base = string(data)
	}
	// Care reads current GitHub state through the production HTTP observer.
	publishedData, _ := os.ReadFile(filepath.Join(shared, "published-body"))
	publishedBody := string(publishedData)
	repository := os.Getenv("OWNERSHIP_REPOSITORY")
	remoteHead := func() string {
		out, err := exec.Command("git", "-C", provider.root, "rev-parse", "--verify", "refs/heads/dirigent/issue-841").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues"):
			f, _ := os.OpenFile(filepath.Join(shared, "issue-inventories"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			fmt.Fprintln(f, "inventory")
			f.Close()
			issues := []map[string]any{{"number": 841, "title": "Ownership issue", "body": "Implement a feature", "state": "open", "labels": []map[string]string{{"name": "dirigent:ready"}}}}
			if _, err := os.Stat(filepath.Join(shared, "second-issue-eligible")); err == nil {
				issues = append(issues, map[string]any{"number": 844, "title": "Next eligible issue", "body": "Analyze next issue", "state": "open", "labels": []map[string]string{{"name": "dirigent:ready"}}})
			}
			json.NewEncoder(w).Encode(issues)
		case strings.HasSuffix(r.URL.Path, "/issues/844"):
			json.NewEncoder(w).Encode(map[string]any{"number": 844, "title": "Next eligible issue", "body": "Analyze next issue", "state": "open", "updated_at": "2026-09-04T09:00:00Z", "labels": []map[string]string{{"name": "dirigent:ready"}}})
		case r.URL.Path == "/graphql":
			var request struct {
				Variables struct {
					Number int64 `json:"number"`
				} `json:"variables"`
			}
			json.NewDecoder(r.Body).Decode(&request)
			head := provider.base
			if request.Variables.Number == 843 {
				head = remoteHead()
			}
			// These journeys exercise the care turn, so each pull request
			// already carries a marked Dirigent review covering its current
			// reviewed change and gets no review pass.
			change := strings.Repeat("a", 64)
			if request.Variables.Number == 843 && head != "" {
				if _, identity, err := workspace.ReviewedChange(r.Context(), provider.root, provider.base, head); err == nil {
					change = identity
				}
			}
			reviewed := map[string]any{"id": "seam-review", "body": "Reviewed.\n" + workerapi.ReviewMarker(1, change), "url": "https://github.com/" + repository + "/pull/843#seam-review", "createdAt": "2026-09-04T09:00:00Z", "updatedAt": "2026-09-04T09:00:00Z", "viewerDidAuthor": true, "author": map[string]string{"__typename": "Bot", "login": "dirigent[bot]"}}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"defaultBranchRef": map[string]string{"name": "main"}, "pullRequest": map[string]any{"number": 843, "headRefOid": head, "baseRefOid": provider.base, "state": "OPEN", "mergeStateStatus": "CLEAN", "baseRefName": "main", "baseRef": map[string]any{"name": "main", "branchProtectionRule": nil}, "feedback": map[string]any{"nodes": []any{reviewed}, "pageInfo": map[string]bool{"hasNextPage": false}}, "reviewThreads": map[string]any{"nodes": []any{}, "pageInfo": map[string]bool{"hasNextPage": false}}, "body": publishedBody, "closingIssuesReferences": map[string]any{"nodes": []map[string]any{{"number": 841, "repository": map[string]string{"nameWithOwner": repository}}}, "pageInfo": map[string]bool{"hasNextPage": false}}}}}})
		case strings.HasSuffix(r.URL.Path, "/timeline"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/dependencies/blocked_by"):
			fmt.Fprint(w, `[{"number":840,"state":"closed","state_reason":"completed"}]`)
		case strings.HasSuffix(r.URL.Path, "/issues/840"):
			os.WriteFile(filepath.Join(shared, "prerequisite-observed"), nil, 0600)
			fmt.Fprint(w, `{"number":840,"state":"closed","state_reason":"completed","title":"Prerequisite","body":"Completed prerequisite"}`)
		case strings.Contains(r.URL.Path, "/branches/") && !strings.Contains(r.URL.Path, "/rules/"):
			fmt.Fprint(w, `{"protected":false}`)
		case strings.Contains(r.URL.Path, "/rules/branches/"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)

		case r.URL.Path == "/repos/"+repository:
			fmt.Fprint(w, `{"default_branch":"main"}`)
		case strings.HasSuffix(r.URL.Path, "/issues/841"):
			spec, _ := os.ReadFile(filepath.Join(shared, "current-spec"))
			if len(spec) == 0 {
				spec = []byte("Implement a feature")
			}
			state := "open"
			if _, err := os.Stat(filepath.Join(shared, "issue-closed")); err == nil {
				state = "closed"
			}
			json.NewEncoder(w).Encode(map[string]any{"number": 841, "title": "Ownership issue", "body": string(spec), "state": state, "updated_at": "2026-09-04T09:00:00Z", "labels": []map[string]string{{"name": "dirigent:ready"}}})
		case strings.HasSuffix(r.URL.Path, "/commits/main"):
			json.NewEncoder(w).Encode(map[string]string{"sha": provider.base})
		case strings.Contains(r.URL.Path, "/compare/"):
			behind := 0
			if os.Getenv("OWNERSHIP_UPDATE_MATRIX") != "" && remoteHead() != "" {
				if err := exec.Command("git", "-C", provider.root, "merge-base", "--is-ancestor", provider.base, remoteHead()).Run(); err != nil {
					behind = 1
				}
			}
			fmt.Fprintf(w, `{"behind_by":%d}`, behind)
		case strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": provider.base}})
		case strings.Contains(r.URL.Path, "/git/ref/heads/"):
			if head := remoteHead(); head != "" && strings.HasSuffix(r.URL.Path, "/dirigent/issue-841") {
				json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": head}})
			} else {
				http.NotFound(w, r)
			}
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			if r.Method == "POST" {
				if os.Getenv("OWNERSHIP_MATRIX") == "" {
					if _, err := os.Stat(filepath.Join(shared, "rejected-token")); os.IsNotExist(err) {
						os.WriteFile(filepath.Join(shared, "rejected-token"), nil, 0600)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
				}
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				publishedBody, _ = body["body"].(string)
				os.WriteFile(filepath.Join(shared, "published-body"), []byte(publishedBody), 0600)
				count, _ := os.OpenFile(filepath.Join(shared, "created-prs"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				fmt.Fprintln(count, "843")
				count.Close()
				if phase, _ := os.ReadFile(filepath.Join(shared, "phase")); string(phase) == "publication" {
					os.WriteFile(filepath.Join(shared, "phase-entered"), []byte("publication"), 0600)
					<-r.Context().Done()
					return
				}
				if os.Getenv("OWNERSHIP_UPDATE_MATRIX") != "" {
					os.WriteFile(filepath.Join(provider.root, "README"), []byte("target"), 0600)
					for _, args := range [][]string{{"add", "README"}, {"-c", "user.name=Journey", "-c", "user.email=journey@example.com", "commit", "-m", "Advance target"}} {
						if data, err := exec.Command("git", append([]string{"-C", provider.root}, args...)...).CombinedOutput(); err != nil {
							t.Errorf("advance target: %s %v", data, err)
						}
					}
					data, err := exec.Command("git", "-C", provider.root, "rev-parse", "main").Output()
					if err != nil {
						t.Error(err)
					}
					provider.base = strings.TrimSpace(string(data))
					os.WriteFile(filepath.Join(shared, "current-base"), []byte(provider.base), 0600)
				}
				fmt.Fprint(w, `{"number":843}`)
			} else if r.URL.Query().Get("head") == "" {
				f, _ := os.OpenFile(filepath.Join(shared, "pr-inventories"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
				fmt.Fprintln(f, "inventory")
				f.Close()
				prs := []map[string]any{}
				if _, err := os.Stat(filepath.Join(shared, "unwatch-pr842")); os.IsNotExist(err) {
					prs = append(prs, map[string]any{"number": 842, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "labels": []map[string]string{{"name": "dirigent:watch"}}, "head": map[string]any{"ref": "feature", "sha": provider.base, "repo": map[string]string{"full_name": repository}}, "base": map[string]any{"ref": "main", "sha": provider.base}})
				}
				if publishedBody != "" {
					prs = append(prs, map[string]any{"number": 843, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "labels": []map[string]string{{"name": "dirigent:watch"}}, "head": map[string]any{"ref": "dirigent/issue-841", "sha": remoteHead(), "repo": map[string]string{"full_name": repository}}, "base": map[string]any{"ref": "main", "sha": provider.base}})
				}
				json.NewEncoder(w).Encode(prs)
			} else if publishedBody == "" || !strings.HasSuffix(r.URL.Query().Get("head"), ":dirigent/issue-841") {
				fmt.Fprint(w, `[]`)
			} else {
				state, base := "open", "main"
				change, _ := os.ReadFile(filepath.Join(shared, "human-pr-change"))
				if string(change) == "closed" {
					state = "closed"
				}
				if string(change) == "retargeted" {
					base = "release"
				}
				json.NewEncoder(w).Encode([]map[string]any{{"number": 843, "state": state, "body": publishedBody, "head": map[string]any{"ref": "dirigent/issue-841", "sha": remoteHead(), "repo": map[string]string{"full_name": repository}}, "base": map[string]string{"ref": base}}})
			}
		case strings.HasSuffix(r.URL.Path, "/labels/dirigent:watch"):
			fmt.Fprint(w, `{"name":"dirigent:watch"}`)
		case strings.HasSuffix(r.URL.Path, "/labels"):
			fmt.Fprint(w, `[{"name":"dirigent:watch"}]`)
		case strings.HasSuffix(r.URL.Path, "/pulls/843"):
			json.NewEncoder(w).Encode(map[string]any{"number": 843, "title": "Published issue", "body": publishedBody, "state": "open", "labels": []map[string]string{{"name": "dirigent:watch"}}, "updated_at": "2026-09-04T09:00:00Z", "draft": false, "mergeable": true, "mergeable_state": "clean", "head": map[string]any{"ref": "dirigent/issue-841", "sha": remoteHead(), "repo": map[string]string{"full_name": repository}}, "base": map[string]any{"ref": "main", "sha": provider.base, "repo": map[string]string{"full_name": repository}}})
		case strings.HasSuffix(r.URL.Path, "/pulls/842"):
			fmt.Fprintf(w, `{"number":842,"title":"Care","state":"open","labels":[{"name":"dirigent:watch"}],"updated_at":"2026-09-04T09:00:00Z","draft":false,"mergeable":true,"mergeable_state":"clean","head":{"ref":"feature","sha":"%s","repo":{"full_name":"%s"}},"base":{"ref":"main","sha":"%s","repo":{"full_name":"%s"}}}`, provider.base, os.Getenv("OWNERSHIP_REPOSITORY"), provider.base, os.Getenv("OWNERSHIP_REPOSITORY"))
		case strings.HasSuffix(r.URL.Path, "/annotations"):
			fmt.Fprint(w, `[{"annotation_level":"failure","message":"The job was not started because recent account payments have failed or your spending limit needs to be increased"}]`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			if _, err := os.Stat(filepath.Join(shared, "ci-pending")); err == nil {
				fmt.Fprint(w, `{"check_runs":[{"id":123,"name":"CI","status":"in_progress","conclusion":null}]}`)
			} else if _, err := os.Stat(filepath.Join(shared, "ci-billing")); err == nil {
				fmt.Fprint(w, `{"check_runs":[{"id":123,"name":"CI","status":"completed","conclusion":"failure"}]}`)
			} else {
				fmt.Fprint(w, `{"check_runs":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			fmt.Fprint(w, `[]`)
		default:
			fmt.Fprintln(os.Stdout, "unhandled external request", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer github.Close()
	target, _ := url.Parse(github.URL)
	http.DefaultTransport = ownershipTransport{target: target, underlying: http.DefaultTransport}
	newIssueAgent = func(string, controlroot.Policy) (agenthost.Host, error) { return provider, nil }
	newCareAgents = func(string, []controlroot.ProviderPolicy, time.Duration) (agenthost.Host, error) {
		return provider, nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := []string{"start", "--foreground"}
	_, supervised := os.Stat(filepath.Join(shared, "supervised-retry"))
	if supervised == nil {
		args = []string{"implement", "841"}
	}
	if err := run(ctx, args, strings.NewReader(""), os.Stdout); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	if supervised == nil {
		os.WriteFile(filepath.Join(shared, "one-shot-complete"), nil, 0600)
	}

}

func TestExclusiveOwnershipAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails ownership fixture")
	}
	shared := testenv.TempDir(t)
	origin := os.Getenv("OWNERSHIP_ORIGIN")
	base := os.Getenv("OWNERSHIP_BASE")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", origin}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	root := filepath.Join(shared, "one/.dirigent")
	other := filepath.Join(shared, "two/.dirigent")
	os.MkdirAll(filepath.Dir(root), 0700)
	os.MkdirAll(filepath.Dir(other), 0700)
	binary := filepath.Join(shared, "dirigent")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", out, err)
	}
	storeChildMachineLogin(t, os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	project, _ := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	for _, control := range []string{root, other} {
		checkout := filepath.Dir(control)
		if out, err := exec.Command("git", "init", checkout).CombinedOutput(); err != nil {
			t.Fatalf("git init: %s %v", out, err)
		}
		if out, err := exec.Command("git", "-C", checkout, "remote", "add", "origin", "https://github.com/"+os.Getenv("OWNERSHIP_REPOSITORY")+".git").CombinedOutput(); err != nil {
			t.Fatalf("origin: %s %v", out, err)
		}
		policy := controlroot.Default(os.Getenv("WORKER_V1_BASE_URL"), project, os.Getenv("OWNERSHIP_REPOSITORY"))
		policy.Verify = "true"
		if _, err := controlroot.Write(checkout, policy); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(control, cacheRoot string, args ...string) *exec.Cmd {
		cmd := exec.Command(binary, args...)
		cmd.Dir = filepath.Dir(control)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cacheRoot)
		return cmd
	}
	// The transport adapter substitutes only the external remote argument. Every
	// Git command and all ancestry/expected-head decisions remain production code.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(shared, "transport")
	os.Mkdir(shim, 0700)
	script := fmt.Sprintf("#!/usr/bin/python3\nimport os,sys\nargs=sys.argv[1:]\nif any(x in args for x in ['clone','fetch','push','ls-remote']): args=['-c',%q]+args\nos.execv(%q, [%q]+args)\n", "url."+origin+".insteadOf=https://github.com/"+os.Getenv("OWNERSHIP_REPOSITORY")+".git", realGit, realGit)
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(shared, "cache")
	child := func(mode, control, cacheRoot string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOwnershipEngineProcess$", "-test.v")
		cmd.Dir = filepath.Dir(control)
		cmd.Env = append(os.Environ(), "PATH="+shim+":"+os.Getenv("PATH"), "OWNERSHIP_CHILD="+mode, "OWNERSHIP_ROOT="+control, "OWNERSHIP_SHARED="+shared, "OWNERSHIP_ORIGIN="+origin, "OWNERSHIP_BASE="+base, "XDG_CACHE_HOME="+cacheRoot)
		return cmd
	}
	logPath := filepath.Join(shared, "engine.log")
	log, _ := os.Create(logPath)
	defer log.Close()
	setMode := func(mode string) {
		command := exec.Command("../../../rails/bin/rails", "runner", "Project.find(ENV.fetch('WORKER_V1_PROJECT_ID')).update!(development_mode: ENV.fetch('ISSUE_TEST_MODE'))")
		command.Dir = "../../../rails"
		command.Path, _ = filepath.Abs("../../../rails/bin/rails")
		command.Args[0] = command.Path
		command.Env = append(os.Environ(), "RAILS_ENV=test", "ISSUE_TEST_MODE="+mode)
		if data, err := command.CombinedOutput(); err != nil {
			t.Fatalf("mode: %s %v", data, err)
		}
	}
	waitConnected := func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			state, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
			if err == nil && state.Snapshot.Health.Coordinator == "connected" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("worker did not connect")
	}
	waitSelection := func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(shared, "selection-observed")); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("worker did not complete its first selection pass")
	}
	setMode("observation_only")
	readOnly := child("read-only", root, cache)
	readOnly.Stdout, readOnly.Stderr = log, log
	if err := readOnly.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { readOnly.Process.Kill(); readOnly.Wait() }()
	waitConnected()
	waitSelection()
	if _, err := os.Stat(filepath.Join(shared, "issue-agent")); !os.IsNotExist(err) {
		t.Fatal("read-only worker implemented issue")
	}
	if _, err := os.Stat(filepath.Join(shared, "controller-tokens")); !os.IsNotExist(err) {
		t.Fatal("read-only worker minted write credentials")
	}
	if _, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := readOnly.Wait(); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(shared, "pr-agent"))
	os.Remove(filepath.Join(shared, "selection-observed"))
	setMode("supervised")
	first := child("run", root, cache)
	first.Stdout = log
	first.Stderr = log
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { first.Process.Kill(); first.Wait() }()
	waitFile := func(name string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(shared, name)); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		data, _ := os.ReadFile(logPath)
		state, _ := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
		t.Fatalf("missing %s: %s; health %+v", name, data, state.Snapshot)
	}
	waitConnected()
	waitSelection()
	if _, err := os.Stat(filepath.Join(shared, "issue-agent")); !os.IsNotExist(err) {
		t.Fatal("supervised worker selected an unsolicited issue")
	}
	if err := sendSchedulingHint(os.Getenv("OWNERSHIP_REPOSITORY"), "issue", 841, "supervised-unrequested-hint"); err != nil {
		t.Fatal(err)
	}
	// Give normal scheduling several passes to consume this targeted hint.
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(shared, "issue-agent")); !os.IsNotExist(err) {
		t.Fatal("supervised webhook started an unrequested issue")
	}
	if data, err := cli(root, cache, "reconcile", "--kind", "issue", "--number", "841").CombinedOutput(); err != nil {
		t.Fatalf("manual selection: %s %v", data, err)
	}
	os.Remove(filepath.Join(shared, "pr-agent"))
	waitFile("issue-agent")
	snapshot, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
	if err != nil {
		t.Fatal(err)
	}
	runID := snapshot.Snapshot.RunID
	if snapshot.Snapshot.Owner == "" || lenActiveTasks(snapshot.Snapshot) != 1 {
		t.Fatalf("missing owner/task: %+v", snapshot.Snapshot)
	}
	if out, err := cli(other, cache, "engine").CombinedOutput(); err == nil || !strings.Contains(string(out), "already owns") {
		t.Fatalf("duplicate local engine: %s %v", out, err)
	}
	if out, err := cli(other, cache, "start", "--foreground").CombinedOutput(); err != nil || !strings.Contains(string(out), fmt.Sprint(first.Process.Pid)) {
		t.Fatalf("local reuse: %s %v", out, err)
	}
	if out, err := cli(other, filepath.Join(shared, "other-machine"), "start", "--foreground").CombinedOutput(); err == nil || !strings.Contains(string(out), "ownership_conflict") {
		t.Fatalf("remote duplicate: %s %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(shared, "pr-agent")); !os.IsNotExist(err) {
		t.Fatal("PR agent overlapped issue agent")
	}
	// Crash the controller while its owned external execution remains alive.
	waitFile("agent-pid")
	oldPID, _ := os.ReadFile(filepath.Join(shared, "agent-pid"))
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	first.Wait()
	if out, err := cli(other, filepath.Join(shared, "crash-other-machine"), "start", "--foreground").CombinedOutput(); err == nil || !strings.Contains(string(out), "ownership_conflict") {
		t.Fatalf("disconnected takeover: %s %v", out, err)
	}
	os.Remove(filepath.Join(shared, "issue-agent"))
	os.Remove(filepath.Join(shared, "agent-pid"))
	// The explicit supervised target survives interruption; automatic policy
	// also lets the same serial engine continue with the waiting PR care task.
	setMode("automatic")
	first = child("restart", root, cache)
	first.Stdout = log
	first.Stderr = log
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	waitFile("issue-agent")
	resumed, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
	if err != nil || resumed.Snapshot.RunID == runID {
		t.Fatalf("new run was not acquired after stopping previous execution: %+v %v", resumed, err)
	}
	if data, err := os.ReadFile("/proc/" + strings.TrimSpace(string(oldPID)) + "/stat"); err == nil && !strings.Contains(string(data), ") Z ") && !strings.Contains(string(data), ") X ") {
		t.Fatal("previous agent still executing after ownership transfer")
	}
	railsPID, err := strconv.Atoi(os.Getenv("WORKER_RAILS_PID"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(railsPID, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(railsPID, syscall.SIGCONT)
	time.AfterFunc(6*time.Second, func() { _ = syscall.Kill(railsPID, syscall.SIGCONT) })
	os.WriteFile(filepath.Join(shared, "allow-issue"), []byte("continue"), 0600)
	waitFile("pr-agent")
	state, _ := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
	t.Logf("completed issue state: %+v", state.Snapshot.Tasks)
	// The issue was committed and pushed through its real execution workspace.
	if git("rev-parse", "refs/heads/dirigent/issue-841") == base {
		t.Fatal("issue did not publish a changed commit")
	}
	if _, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		data, _ := os.ReadFile(logPath)
		t.Fatalf("drain: %v %s", err, data)
	}

	waitFile("lost-report")
	waitFile("prerequisite-observed")
	waitFile("rejected-token")
	tokens, _ := os.ReadFile(filepath.Join(shared, "controller-tokens"))
	if strings.Count(string(tokens), "token\n") < 2 {
		t.Fatalf("controller credential was not refreshed: %s", tokens)
	}
	// Retire the transient effect rows and disposable local state. Recreate
	// GitHub's PR event, then let normal startup and scheduling select care.
	rails := exec.Command("../../../rails/bin/rails", "runner", `
      project = Project.find(ENV.fetch("WORKER_V1_PROJECT_ID"))
      publication = project.publications.sole
      abort "wrong durable publication" unless publication.issue_number == 841 && publication.pull_request_number == 843
      task = publication.task
      abort "missing task attempt history" unless task.task_attempts.order(:number).pluck(:status) == %w[interrupted completed]
      abort "reconnect spent execution budget" unless task.retry_count.zero?
      project.resource_monitors.where(resource_kind: "pull_request", resource_number: 842).update_all(selected: false)
      RepositoryEvents::Record.call(repository_binding: project.repository_binding, source: "poll", event_type: "safety_poll",
        action: "observed", resource_kind: "pull_request", resource_number: 843, head_sha: publication.head_sha,
        metadata: { "labels" => ["dirigent:watch"], "fork" => false, "state" => "open", "head_ref" => publication.branch,
          "base_ref" => "main", "base_sha" => ENV.fetch("OWNERSHIP_BASE") })
    `)
	rails.Dir = "../../../rails"
	rails.Path, _ = filepath.Abs("../../../rails/bin/rails")
	rails.Args[0] = rails.Path
	rails.Env = append(os.Environ(), "RAILS_ENV=test")
	if out, err := rails.CombinedOutput(); err != nil {
		t.Fatalf("durable publication: %s %v", out, err)
	}
	os.WriteFile(filepath.Join(shared, "unwatch-pr842"), nil, 0600)
	for _, directory := range []string{"state", "logs", "workspaces"} {
		if err := os.RemoveAll(filepath.Join(root, directory)); err != nil {
			t.Fatal(err)
		}
	}
	os.Remove(filepath.Join(shared, "issue-agent"))
	root = other
	cache = filepath.Join(shared, "replacement-machine-cache")
	first = child("care-after-state-loss", root, cache)
	first.Stdout, first.Stderr = log, log
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	waitFile("published-pr-agent")
	deadline := time.Now().Add(10 * time.Second)
	visible := false
	for time.Now().Before(deadline) {
		response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
		if err == nil {
			for _, task := range response.Snapshot.Tasks {
				if task.ResourceNumber == 841 && task.DurableTaskID != "" && task.AttemptID != "" && task.AttemptOutcome == "completed" && strings.HasSuffix(task.PullRequestURL, "/pull/843") {
					visible = true
				}
			}
		}
		if visible {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !visible {
		t.Fatal("published task missing from command center after clearing local state")
	}
	if _, err := os.Stat(filepath.Join(shared, "issue-agent")); !os.IsNotExist(err) {
		t.Fatal("published issue executed again")
	}
	created, _ := os.ReadFile(filepath.Join(shared, "created-prs"))
	if string(created) != "843\n" {
		t.Fatalf("duplicate PR publication: %s", created)
	}
	if _, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		data, _ := os.ReadFile(logPath)
		t.Fatalf("care drain: %v %s", err, data)
	}
	// A completed run cannot report health or refresh credentials after handoff.
	post := func(path string, body string) int {
		req, _ := http.NewRequest("POST", os.Getenv("WORKER_V1_BASE_URL")+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+os.Getenv("WORKER_V1_MACHINE_LOGIN"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := post("/worker/v1/sessions/"+runID+"/heartbeats", `{"health_state":"idle"}`); status != 403 {
		t.Fatalf("stale health accepted: %d", status)
	}
	if status := post("/worker/v1/github/read-authorization", fmt.Sprintf(`{"session_id":%q}`, runID)); status != 403 {
		t.Fatalf("stale credentials accepted: %d", status)
	}
}
func lenActiveTasks(snapshot *localengine.Snapshot) int {
	count := 0
	for _, task := range snapshot.Tasks {
		if task.Active() {
			count++
		}
	}
	return count
}
