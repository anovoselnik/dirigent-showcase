package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

func (p *ownershipProvider) runInterruptedIssue(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	for _, name := range []string{"abandoned.txt", "implemented.txt", ".verification-stop"} {
		if _, err := os.Stat(filepath.Join(request.Task.Workspace, name)); !os.IsNotExist(err) {
			return agenthost.Result{}, fmt.Errorf("fresh agent inherited %s", name)
		}
	}
	turns, err := os.OpenFile(filepath.Join(p.shared, "agent-turns"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return agenthost.Result{}, err
	}
	fmt.Fprintln(turns, "fresh")
	turns.Close()
	if err := os.WriteFile(filepath.Join(p.shared, "latest-prompt"), []byte(request.Prompt), 0600); err != nil {
		return agenthost.Result{}, err
	}
	phase, _ := os.ReadFile(filepath.Join(p.shared, "phase"))
	if os.Getenv("OWNERSHIP_CARE_MATRIX") != "" {
		phase = nil
	}
	if string(phase) == "editing" {
		scratch, err := taskprocess.TempDir(ctx, "agent-state-")
		if err != nil {
			return agenthost.Result{}, err
		}
		os.WriteFile(filepath.Join(scratch, "session"), []byte("abandoned agent state"), 0600)
		cmd := exec.Command("sh", "-c", `trap '' TERM; echo abandoned > "$1"; echo $$ > "$2"; while :; do echo abandoned >> "$1"; sleep 0.02; done`, "sh", filepath.Join(request.Task.Workspace, "abandoned.txt"), filepath.Join(p.shared, "phase-entered"))
		if err := taskprocess.Run(ctx, cmd); err != nil {
			return agenthost.Result{}, err
		}
	}
	if string(phase) == "verification" {
		os.WriteFile(filepath.Join(request.Task.Workspace, ".verification-stop"), []byte("wait"), 0600)
	}
	if os.Getenv("OWNERSHIP_UPDATE_MATRIX") != "" {
		os.WriteFile(filepath.Join(request.Task.Workspace, "README"), []byte("feature"), 0600)
	}
	if os.Getenv("OWNERSHIP_SCHEDULING") != "" {
		if err := sendSchedulingHint(os.Getenv("OWNERSHIP_REPOSITORY"), "issue", 841, fmt.Sprintf("during-issue-%d", os.Getpid())); err != nil {
			return agenthost.Result{}, err
		}
	}
	os.WriteFile(filepath.Join(request.Task.Workspace, "implemented.txt"), []byte("fresh implementation"), 0600)
	return agenthost.Result{SchemaVersion: 2, Summary: "Implemented", Description: agenthost.ImplementationDescription{Title: "Implement issue", Why: "The current issue requests a feature.", Changes: []string{"Implement the current feature.", "Use the current repository baseline."}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{}, ProposePublication: true}, nil
}

func TestInterruptedIssuePhasesAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails process fixture")
	}
	for _, phase := range []string{"editing", "verification", "commit", "push", "publication", "acknowledgment"} {
		for _, stop := range []string{"graceful", "hard"} {
			t.Run(phase+"/"+stop, func(t *testing.T) { interruptedIssueJourney(t, phase, stop, "") })
		}
	}
	t.Run("human-modified-orphan", func(t *testing.T) { interruptedIssueJourney(t, "push", "hard", "human") })
	t.Run("supervised-ineligible-issue", func(t *testing.T) { interruptedIssueJourney(t, "editing", "hard", "supervised-ineligible") })
	for _, change := range []string{"closed", "retargeted", "supervised-closed", "supervised-retargeted"} {
		t.Run(change+"-publication", func(t *testing.T) { interruptedIssueJourney(t, "publication", "hard", change) })
	}
}

func interruptedIssueJourney(t *testing.T, phase, stop, humanChange string) {
	handoff := strings.HasPrefix(humanChange, "handoff-")
	scheduling := humanChange == "scheduling"
	update := humanChange == "update"
	ciWait := humanChange == "care-ci"
	billing := humanChange == "care-billing"
	care := humanChange == "care" || update || ciWait || billing
	supervised := strings.HasPrefix(humanChange, "supervised-")
	humanChange = strings.TrimPrefix(humanChange, "supervised-")
	collision := humanChange == "human"
	shared := testenv.TempDir(t)
	root := filepath.Join(shared, "checkout/.dirigent")
	origin := filepath.Join(shared, "origin")
	os.MkdirAll(filepath.Dir(root), 0700)
	os.Mkdir(origin, 0700)
	git := func(directory string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", directory}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Journey", "GIT_AUTHOR_EMAIL=journey@example.com", "GIT_COMMITTER_NAME=Journey", "GIT_COMMITTER_EMAIL=journey@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git(origin, "init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
	git(origin, "add", ".")
	git(origin, "commit", "-m", "Base")
	base := git(origin, "rev-parse", "HEAD")
	if scheduling {
		git(origin, "branch", "feature")
	}
	rails := func(script string, environment ...string) string {
		t.Helper()
		path, _ := filepath.Abs("../../../rails/bin/rails")
		cmd := exec.Command(path, "runner", script)
		cmd.Dir = "../../../rails"
		cmd.Env = append(append(os.Environ(), "RAILS_ENV=test"), environment...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Rails journey: %s %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	fixture := strings.Split(rails(`
      parent = Project.find(ENV.fetch("WORKER_V1_PROJECT_ID"))
      suffix = SecureRandom.hex(5)
      project = Project.create!(organization: parent.organization, created_by: parent.created_by, name: "Fresh issue #{suffix}", development_mode: "automatic", effect_policy: { "enabled" => false, "allowed_kinds" => [], "branch_update" => { "strategy" => "manual", "conflicts" => "manual", "max_attempts" => 0, "timeout_seconds" => 0, "owned_pull_requests" => [] } })
      binding = project.create_repository_binding!(organization: parent.organization, provider_repository_id: (900_000_000 + SecureRandom.random_number(100_000_000)).to_s, provider_installation_id: "9001", owner: "Dirigent", name: "fresh", full_name: "Dirigent/fresh-#{suffix}", default_branch: "main", private: true, html_url: "https://github.com/Dirigent/fresh-#{suffix}")
      ResourceMonitor.create!(organization: parent.organization, project: project, repository_binding: binding, resource_kind: "issue", resource_number: 841)
      _, login = MachineLogin.issue!(user: parent.created_by, name: "seam #{suffix}")
      puts project.id, login, binding.normalized_full_name
    `), "\n")
	if len(fixture) != 3 {
		t.Fatal("invalid project fixture")
	}
	project, _ := strconv.ParseInt(fixture[0], 10, 64)

	t.Cleanup(func() {
		rails(`
      project = Project.find(ENV.fetch("FRESH_PROJECT_ID"))
      project.publications.delete_all
      TaskAttempt.where(task_id: project.tasks.select(:id)).delete_all
      NotificationIntent.where(project: project).delete_all
      project.tasks.delete_all
      NotificationIntent.where(project: project).delete_all
      project.resource_monitors.delete_all
      project.worker_sessions.delete_all
      project.destroy!
    `, "FRESH_PROJECT_ID="+fixture[0])
	})
	if update {
		rails(`project=Project.find(ENV.fetch("FRESH_PROJECT_ID")); project.update!(effect_policy: project.effect_policy.merge("branch_update" => { "strategy" => "rebase", "conflicts" => "agent", "max_attempts" => 3, "timeout_seconds" => 600, "owned_pull_requests" => [] }))`, "FRESH_PROJECT_ID="+fixture[0])
	}
	git(filepath.Dir(root), "init")
	git(filepath.Dir(root), "remote", "add", "origin", "https://github.com/"+fixture[2]+".git")
	// One verify command serves both workspaces; issue workspaces can be held
	// in verification, and PR workspaces check the care repair.
	pullRequestCheck := "test -f implemented.txt"
	if care {
		pullRequestCheck += " && test -f repaired.txt"
		os.WriteFile(filepath.Join(shared, "unwatch-pr842"), nil, 0600)
	}
	if update {
		pullRequestCheck = `test -f implemented.txt && test "$(cat README)" = resolved`
	}
	policy := controlroot.Default(os.Getenv("WORKER_V1_BASE_URL"), project, fixture[2])
	policy.Verify = `case "$DIRIGENT_WORKSPACE" in
*/pull_request-*) ` + pullRequestCheck + ` ;;
*) if test -f .verification-stop; then echo waiting > .verification-entered; while :; do sleep 1; done; fi; test -f implemented.txt ;;
esac`
	if _, err := controlroot.Write(filepath.Dir(root), policy); err != nil {
		t.Fatal(err)
	}
	settings, _ := os.ReadFile(filepath.Join(root, "config.toml"))
	realGit, _ := exec.LookPath("git")
	shim := filepath.Join(shared, "transport")
	os.Mkdir(shim, 0700)
	// The wrapper only withholds completion after actual Git operations. The
	// production controller still selects arguments and owns all Git decisions.
	script := fmt.Sprintf(`#!/usr/bin/python3
import os,sys,subprocess,time
args=sys.argv[1:]
shared=%q
phase=open(shared+'/phase').read() if os.path.exists(shared+'/phase') else ''
if %s and not any('pull_request-843' in x for x in args): phase=''
operation='commit' if 'commit-tree' in args else 'push' if 'push' in args else ''
if any(x in args for x in ['clone','fetch','push','ls-remote']): args=['-c',%q]+args
if phase == 'update-push': phase='push'
if phase == 'before-push' and operation == 'push':
    open(shared+'/phase-entered','w').write(str(os.getpid()))
    while True: time.sleep(0.02)
if phase == operation and operation:
    code=subprocess.call([%q]+args)
    if code: sys.exit(code)
    open(shared+'/phase-entered','w').write(str(os.getpid()))
    while True: time.sleep(0.02)
os.execv(%q,[%q]+args)
`, shared, map[bool]string{true: "True", false: "False"}[care], "url."+origin+".insteadOf=https://github.com/"+fixture[2]+".git", realGit, realGit, realGit)
	os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0700)
	logPath := filepath.Join(shared, "engine.log")
	log, _ := os.Create(logPath)
	defer log.Close()
	var child *exec.Cmd
	cacheRoot := filepath.Join(shared, "cache")
	start := func() {
		child = exec.Command(os.Args[0], "-test.run=^TestOwnershipEngineProcess$", "-test.v")
		child.Dir = filepath.Dir(root)
		child.Env = append(os.Environ(), "WORKER_V1_MACHINE_LOGIN="+fixture[1], "WORKER_V1_PROJECT_ID="+fixture[0], "OWNERSHIP_REPOSITORY="+fixture[2], "PATH="+shim+":"+os.Getenv("PATH"), "OWNERSHIP_CHILD=matrix", "OWNERSHIP_MATRIX=1", "OWNERSHIP_ROOT="+root, "OWNERSHIP_SHARED="+shared, "OWNERSHIP_ORIGIN="+origin, "OWNERSHIP_BASE="+base, "XDG_CACHE_HOME="+cacheRoot)
		if scheduling {
			child.Env = append(child.Env, "OWNERSHIP_SCHEDULING=1")
		}
		if care {
			child.Env = append(child.Env, "OWNERSHIP_CARE_MATRIX=1")
		}
		if update {
			child.Env = append(child.Env, "OWNERSHIP_UPDATE_MATRIX=1")
		}
		child.Stdout, child.Stderr = log, log
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		if child != nil && child.Process != nil {
			child.Process.Kill()
			child.Wait()
		}
	}()
	wait := func(description string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			if ready() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		data, _ := os.ReadFile(logPath)
		state, _ := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
		t.Fatalf("missing %s: %s; health %+v; durable %s", description, data, state.Snapshot, rails(`puts Project.find(ENV.fetch("FRESH_PROJECT_ID")).tasks.includes(:resource_monitor).map {|t| [t.resource_monitor.resource_kind,t.resource_monitor.resource_number,t.status,t.outcome,t.failure_code,t.next_check_at].inspect}`, "FRESH_PROJECT_ID="+fixture[0]))
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	interrupt := func(mode string) {
		if mode == "hard" {
			child.Process.Kill()
		} else {
			if _, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "stop"}); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() { done <- child.Wait() }()
		select {
		case <-done:
		case <-time.After(9 * time.Second):
			t.Fatal("stop exceeded finite process shutdown deadline")
		}
	}
	os.WriteFile(filepath.Join(shared, "phase"), []byte(phase), 0600)
	start()
	entered := filepath.Join(shared, "phase-entered")
	if phase == "verification" {
		entered = filepath.Join(root, "workspaces/trees/issue-841/.verification-entered")
	}
	wait("interrupted phase", func() bool { return exists(entered) })
	if scheduling {
		bootLog := os.Getenv("WORKER_SEAM_BOOT_LOG")
		before, err := os.ReadFile(bootLog)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(os.Getenv("WORKER_RAILS_PID"))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil {
			t.Fatal(err)
		}
		wait("Rails process restart", func() bool { after, err := os.ReadFile(bootLog); return err == nil && len(after) > len(before) })
	}
	oldPID, _ := os.ReadFile(filepath.Join(shared, "phase-entered"))
	interrupt(stop)
	if stop == "graceful" {
		engine, err := localengine.Open(localengine.Options{ProjectKey: projectKey(controlroot.Default(os.Getenv("WORKER_V1_BASE_URL"), project, fixture[2])), Root: root, RespectStop: true})
		if err == nil {
			engine.Close()
			t.Fatal("service restarted intentionally stopped execution")
		}
	}
	if handoff {
		oldEngine := rails(`puts Project.find(ENV.fetch("FRESH_PROJECT_ID")).worker_sessions.where.not(run_id:nil).order(:id).last.engine_id`, "FRESH_PROJECT_ID="+fixture[0])
		if humanChange == "handoff-forced" {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := os.ReadFile(filepath.Join(shared, "published-body"))
				if err != nil || !strings.HasSuffix(r.URL.Path, "/pulls") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]any{map[string]any{"number": 843, "body": string(body), "head": map[string]any{"ref": "dirigent/issue-841", "repo": map[string]string{"full_name": fixture[2]}}}})
			}))
			defer provider.Close()
			os.WriteFile(filepath.Join(os.Getenv("WORKER_SEAM_AUTHORITY_DIR"), "github-url"), []byte(provider.URL), 0600)
			rails(`ExecutionHandoff.release!(session: Project.find(ENV.fetch("FRESH_PROJECT_ID")).execution_session)`, "FRESH_PROJECT_ID="+fixture[0], "RUBYOPT=-r"+filepath.Join(mustAbs(t, "../../../rails"), "test/support/worker_seam_github.rb"))
		}
		root = filepath.Join(shared, "replacement/.dirigent")
		cacheRoot = filepath.Join(shared, "replacement-cache")
		os.MkdirAll(filepath.Dir(root), 0700)
		git(filepath.Dir(root), "init")
		git(filepath.Dir(root), "remote", "add", "origin", "https://github.com/"+fixture[2]+".git")
		if _, err := controlroot.Write(filepath.Dir(root), policy); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			replacementEngine := rails(`puts Project.find(ENV.fetch("FRESH_PROJECT_ID")).worker_sessions.where.not(run_id:nil).order(:id).last.engine_id`, "FRESH_PROJECT_ID="+fixture[0])
			if oldEngine == replacementEngine {
				t.Error("replacement reused old machine identity")
			}
		})
	}

	if care {
		publishedAtStop := git(origin, "rev-parse", "dirigent/issue-841")
		if ciWait {
			os.WriteFile(filepath.Join(shared, "ci-pending"), nil, 0600)
		}
		if billing {
			os.WriteFile(filepath.Join(shared, "ci-billing"), nil, 0600)
		}
		os.WriteFile(filepath.Join(shared, "phase"), nil, 0600)
		os.WriteFile(filepath.Join(shared, "execution-order"), nil, 0600)
		os.WriteFile(filepath.Join(shared, "second-issue-eligible"), nil, 0600)
		start()
		wait("another issue during PR review wait", func() bool { return exists(filepath.Join(shared, "second-issue-agent")) })
		wait("PR yielded serial slot", func() bool {
			response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
			if err != nil {
				return false
			}
			for _, task := range response.Snapshot.Tasks {
				if task.ResourceNumber == 843 && (task.State == "waiting" || billing && task.State == "blocked") {
					return true
				}
			}
			return false
		})
		interrupt("graceful")
		order, _ := os.ReadFile(filepath.Join(shared, "execution-order"))
		expectedOrder := "care\nsecond\n"
		if ciWait || billing {
			expectedOrder = "second\n"
		}
		if !strings.HasPrefix(string(order), expectedOrder) {
			t.Fatalf("interrupted PR lost priority: %q", order)
		}
		if update {
			if got := git(origin, "show", "dirigent/issue-841:README"); got != "resolved" {
				t.Fatal(got)
			}
			git(origin, "merge-base", "--is-ancestor", "main", "dirigent/issue-841")
		} else if got := git(origin, "show", "dirigent/issue-841:repaired.txt"); got != "scoped repair" {
			t.Fatal(got)
		}
		if (phase == "push" || phase == "update-push") && git(origin, "rev-parse", "dirigent/issue-841") != publishedAtStop {
			t.Fatal("restart repeated published repair")
		}
		if count := strings.Count(git(origin, "log", "--format=%s", "dirigent/issue-841"), "Repair PR #843"); !update && count != 1 {
			t.Fatalf("repair commits=%d", count)
		}
		if _, err := os.Stat(filepath.Join(root, "workspaces/trees/pull_request-843")); !os.IsNotExist(err) {
			t.Fatal("repair scratch survived", err)
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(oldPID))); err == nil {
			if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && !strings.Contains(string(data), ") Z ") && !strings.Contains(string(data), ") X ") {
				t.Fatal("old repair process survived")
			}
		}
		rails(`
          project=Project.find(ENV.fetch("FRESH_PROJECT_ID"))
          task=project.tasks.joins(:resource_monitor).find_by!(resource_monitors:{resource_kind:"pull_request",resource_number:843})
          abort "missing interrupted repair" unless task.task_attempts.where(status:"interrupted").exists?
          abort "repair wait lost" unless task.status==ENV.fetch("CARE_WAIT_STATE") && task.next_check_at && task.retry_count.zero?
          if ENV.fetch("CARE_WAIT_STATE")=="blocked"
            abort "billing blocker not visible" unless task.outcome.dig("handoff","summary").to_s.include?("billing")
          end
          abort "published repair not recognized" unless task.actions.any? {|a| a["kind"]==ENV.fetch("CARE_ACTION_KIND") && a["state"]=="applied"}
          abort "lost publication mapping" unless project.publications.where(issue_number:841,pull_request_number:843).one?
        `, "FRESH_PROJECT_ID="+fixture[0], "CARE_ACTION_KIND="+map[bool]string{false: "repair_pull_request", true: "rebase_pull_request"}[update], "CARE_WAIT_STATE="+map[bool]string{false: "deferred", true: "blocked"}[billing])
		return
	}
	// Current facts differ from the abandoned turn; only a published PR survives.
	os.WriteFile(filepath.Join(shared, "current-spec"), []byte("Current revised specification"), 0600)
	if phase != "publication" && phase != "acknowledgment" {
		os.WriteFile(filepath.Join(origin, "new-base.txt"), []byte("current base"), 0600)
		git(origin, "add", ".")
		git(origin, "commit", "-m", "Advance current base")
		base = git(origin, "rev-parse", "HEAD")
	}
	humanHead := ""
	if collision {
		git(origin, "checkout", "dirigent/issue-841")
		os.WriteFile(filepath.Join(origin, "human.txt"), []byte("human change"), 0600)
		git(origin, "add", ".")
		git(origin, "commit", "-m", "Human change")
		humanHead = git(origin, "rev-parse", "HEAD")
		git(origin, "checkout", "main")
	}
	if humanChange == "closed" || humanChange == "retargeted" {
		os.WriteFile(filepath.Join(shared, "human-pr-change"), []byte(humanChange), 0600)
	}
	if supervised {
		os.WriteFile(filepath.Join(shared, "supervised-retry"), nil, 0600)
		if humanChange == "ineligible" {
			os.WriteFile(filepath.Join(shared, "issue-closed"), nil, 0600)
		}
	}
	publishedBefore, _ := os.ReadFile(filepath.Join(shared, "published-body"))
	os.WriteFile(filepath.Join(shared, "phase"), nil, 0600)
	start()
	if supervised {
		wait("supervised publication recovery", func() bool { return exists(filepath.Join(shared, "one-shot-complete")) })
		if err := child.Wait(); err != nil {
			t.Fatal(err)
		}
		created, _ := os.ReadFile(filepath.Join(shared, "created-prs"))
		turns, _ := os.ReadFile(filepath.Join(shared, "agent-turns"))
		wanted := "843\n"
		if humanChange == "ineligible" {
			wanted = ""
		}
		if string(created) != wanted || string(turns) != "fresh\n" {
			t.Fatal("supervised recovery repeated implementation/publication")
		}
	} else if phase == "acknowledgment" {
		wait("restart after publication acknowledgement", func() bool {
			response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
			return err == nil && response.Snapshot.Health.Coordinator == "connected"
		})
		created, _ := os.ReadFile(filepath.Join(shared, "created-prs"))
		if string(created) != "843\n" {
			t.Fatal("acknowledged publication was repeated")
		}
	} else if collision {
		wait("actionable collision", func() bool {
			response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
			if err != nil {
				return false
			}
			for _, task := range response.Snapshot.Tasks {
				if task.FailureCode == "publication_ownership_conflict" {
					return true
				}
			}
			return false
		})
		if got := git(origin, "rev-parse", "dirigent/issue-841"); got != humanHead {
			t.Fatal("lost human branch change")
		}
		if exists(filepath.Join(shared, "created-prs")) {
			t.Fatal("published over a human collision")
		}
	} else {
		wait("one completed publication", func() bool {
			response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
			if err != nil {
				return false
			}
			for _, task := range response.Snapshot.Tasks {
				if task.ResourceNumber == 841 && task.State == "completed" {
					return true
				}
			}
			return false
		})
		created, _ := os.ReadFile(filepath.Join(shared, "created-prs"))
		if string(created) != "843\n" {
			t.Fatalf("duplicate publication: %q", created)
		}
		if phase == "publication" {
			turns, _ := os.ReadFile(filepath.Join(shared, "agent-turns"))
			if string(turns) != "fresh\n" {
				t.Fatalf("existing PR was reimplemented: %q", turns)
			}
			publishedAfter, _ := os.ReadFile(filepath.Join(shared, "published-body"))
			if string(publishedAfter) != string(publishedBefore) {
				t.Fatal("recovery changed PR content")
			}
		}
		if phase != "publication" {
			prompt, _ := os.ReadFile(filepath.Join(shared, "latest-prompt"))
			if !strings.Contains(string(prompt), "Current revised specification") || !strings.Contains(string(prompt), base) {
				t.Fatal("retry used obsolete specification/base")
			}
			if got := git(origin, "show", "dirigent/issue-841:implemented.txt"); got != "fresh implementation" {
				t.Fatal(got)
			}
		}
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(oldPID))); err == nil {
		if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && !strings.Contains(string(data), ") Z ") && !strings.Contains(string(data), ") X ") {
			t.Fatal("old child still executing")
		}
	}
	if scheduling {
		// No webhook announces this issue. Periodic inventory must find it while
		// a watched PR receives an uninterrupted stream of replayed hints.
		os.WriteFile(filepath.Join(shared, "second-issue-eligible"), nil, 0600)
		deadline := time.Now().Add(90 * time.Second)
		for !exists(filepath.Join(shared, "second-issue-agent")) && time.Now().Before(deadline) {
			delivery := fmt.Sprintf("noisy-%d", time.Now().UnixNano())
			for range 2 {
				if err := sendSchedulingHint(fixture[2], "pull_request", 842, delivery); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Second)
		}
		if !exists(filepath.Join(shared, "second-issue-agent")) {
			t.Fatal("noisy PR starved issue discovered without a webhook")
		}
		wait("care progress under issue load", func() bool { return exists(filepath.Join(shared, "pr-agent")) })
		rails(`project=Project.find(ENV.fetch("FRESH_PROJECT_ID")); task=project.tasks.joins(:resource_monitor).find_by!(resource_monitors:{resource_kind:"issue",resource_number:841}); abort "task identity or budget lost" unless task.task_attempts.where(status:"interrupted").one? && task.retry_count.zero?; event=project.resource_monitors.find_by!(resource_kind:"issue",resource_number:841).repository_events.order(:id).last; attempt=task.task_attempts.where(status:"completed").first; abort "event received during execution erased" unless event && attempt.event_cursor < event.id; abort "replayed hints duplicated" if GithubWebhookDelivery.where(repository_full_name: project.repository_binding.full_name).group(:provider_delivery_id).having("count(*) > 1").exists?`, "FRESH_PROJECT_ID="+fixture[0])
		for _, kind := range []string{"issue-inventories", "pr-inventories"} {
			data, _ := os.ReadFile(filepath.Join(shared, kind))
			if strings.Count(string(data), "inventory\n") > 4 {
				t.Fatalf("whole repository was rescanned for noisy hints: %s", kind)
			}
		}
	}
	if !supervised {
		interrupt("graceful")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "config.toml")); string(got) != string(settings) {
		t.Fatal("cleanup changed settings")
	}
	if _, err := os.Stat(filepath.Join(root, "workspaces/trees/issue-841")); !os.IsNotExist(err) {
		t.Fatal("issue scratch survived restart", err)
	}
	rails(`
      task = Project.find(ENV.fetch("FRESH_PROJECT_ID")).tasks.joins(:resource_monitor).find_by!(resource_monitors: { resource_kind: "issue", resource_number: 841 })
      abort "stop consumed execution failure budget" unless task.retry_count == 0
      if ENV.fetch("FRESH_PHASE") == "acknowledgment" || ENV.fetch("FRESH_HANDOFF", "") == "handoff-forced"
        abort "acknowledged publication stranded its task" unless task.status == "completed" && task.summary.include?("/pull/843")
      else
        abort "lost interrupted history" unless task.task_attempts.where(status: "interrupted").exists?
      end
    `, "FRESH_PROJECT_ID="+fixture[0], "FRESH_PHASE="+phase, "FRESH_HANDOFF="+humanChange)
}

func TestInterruptedCareAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails process fixture")
	}
	t.Run("pending-ci-yields", func(t *testing.T) { interruptedIssueJourney(t, "push", "hard", "care-ci") })
	t.Run("billing-blocker-yields", func(t *testing.T) { interruptedIssueJourney(t, "push", "hard", "care-billing") })
	for _, phase := range []string{"rebase", "update-push"} {
		for _, stop := range []string{"graceful", "hard"} {
			t.Run(phase+"/"+stop, func(t *testing.T) { interruptedIssueJourney(t, phase, stop, "update") })
		}
	}
	for _, phase := range []string{"editing", "before-push", "push"} {
		for _, stop := range []string{"graceful", "hard"} {
			t.Run(phase+"/"+stop, func(t *testing.T) { interruptedIssueJourney(t, phase, stop, "care") })
		}
	}
}

func (p *ownershipProvider) runInterruptedCare(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	if _, err := os.Stat(filepath.Join(request.Task.Workspace, "abandoned.txt")); !os.IsNotExist(err) {
		return agenthost.Result{}, fmt.Errorf("fresh repair inherited abandoned code")
	}
	f, _ := os.OpenFile(filepath.Join(p.shared, "execution-order"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	fmt.Fprintln(f, "care")
	f.Close()
	head, err := exec.Command("git", "-C", request.Task.Workspace, "rev-parse", "HEAD").Output()
	if err != nil {
		return agenthost.Result{}, err
	}
	result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: strings.TrimSpace(string(head)), BaseSHA: p.base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{}, Verification: []string{}, Handoff: "Waiting for review"}
	if _, err := os.Stat(filepath.Join(request.Task.Workspace, "repaired.txt")); err == nil {
		return agenthost.Result{Care: &result}, nil
	}
	phase, _ := os.ReadFile(filepath.Join(p.shared, "phase"))
	if string(phase) == "editing" {
		cmd := exec.Command("sh", "-c", `trap '' TERM; echo abandoned > "$1"; echo $$ > "$2"; while :; do echo abandoned >> "$1"; sleep 0.02; done`, "sh", filepath.Join(request.Task.Workspace, "abandoned.txt"), filepath.Join(p.shared, "phase-entered"))
		if err := taskprocess.Run(ctx, cmd); err != nil {
			return agenthost.Result{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(request.Task.Workspace, "repaired.txt"), []byte("scoped repair"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	result.Outcome = "blocked"
	result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "843", Body: "Repair current scoped behavior"}}
	return agenthost.Result{Care: &result}, nil
}

func (p *ownershipProvider) runInterruptedUpdate(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	f, _ := os.OpenFile(filepath.Join(p.shared, "execution-order"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	fmt.Fprintln(f, "care")
	f.Close()
	head, err := exec.Command("git", "-C", p.root, "rev-parse", "dirigent/issue-841").Output()
	if err != nil {
		return agenthost.Result{}, err
	}
	result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: strings.TrimSpace(string(head)), BaseSHA: p.base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{}, Verification: []string{}, Handoff: "Waiting for review"}
	if !strings.Contains(request.Prompt, "Resolve ONLY") {
		return agenthost.Result{Care: &result}, nil
	}
	phase, _ := os.ReadFile(filepath.Join(p.shared, "phase"))
	if string(phase) == "rebase" {
		cmd := exec.Command("sh", "-c", `trap '' TERM; echo abandoned > "$1"; echo $$ > "$2"; while :; do echo abandoned >> "$1"; sleep 0.02; done`, "sh", filepath.Join(request.Task.Workspace, "abandoned.txt"), filepath.Join(p.shared, "phase-entered"))
		if err := taskprocess.Run(ctx, cmd); err != nil {
			return agenthost.Result{}, err
		}
	}
	if _, err := os.Stat(filepath.Join(request.Task.Workspace, "abandoned.txt")); !os.IsNotExist(err) {
		return agenthost.Result{}, fmt.Errorf("rebase resumed abandoned conflict state")
	}
	if err := os.WriteFile(filepath.Join(request.Task.Workspace, "README"), []byte("resolved"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "843", Body: "Preserve feature and target behavior"}}
	return agenthost.Result{Care: &result}, nil
}

func TestObservationSchedulingAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails process fixture")
	}
	interruptedIssueJourney(t, "editing", "hard", "scheduling")
}

func sendSchedulingHint(repository, kind string, number int64, delivery string) error {
	event := "issue_comment"
	payload := map[string]any{"action": "edited", "repository": map[string]any{"full_name": repository}, "issue": map[string]any{"number": number, "updated_at": "2026-09-22T00:00:00Z"}}
	if kind == "pull_request" {
		payload["issue"].(map[string]any)["pull_request"] = map[string]any{}
	}
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte("guidance-seam-webhook"))
	mac.Write(body)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "POST", os.Getenv("WORKER_V1_BASE_URL")+"/github/webhooks", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 && response.StatusCode != 202 {
		return fmt.Errorf("hint intake returned %d", response.StatusCode)
	}
	return nil
}
