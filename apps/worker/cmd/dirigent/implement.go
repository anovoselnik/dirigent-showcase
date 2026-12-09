package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func implementIssue(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: dirigent implement <issue-number>")
	}
	number, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || number < 1 {
		return errors.New("implementation requires one explicit positive issue number")
	}
	flags := flag.NewFlagSet("implement", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected implementation arguments")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := controlroot.Discover(cwd)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	policy, err := controlroot.Load(root)
	if err != nil {
		return err
	}
	client, login, err := signedInClient(policy.APIOrigin)
	if err != nil {
		return err
	}
	engine, err := localengine.Open(localengine.Options{ProjectKey: projectKey(policy), Root: filepath.Join(root, ".dirigent"), Repository: policy.Repository, Secrets: engineSecrets(ctx, root, login)})
	if err != nil {
		return fmt.Errorf("supervised one-shot requires the project engine to be stopped: %w", err)
	}
	defer engine.Close()
	ctx = engine.ExecutionContext(ctx)

	session, err := engine.Register(ctx, client, workerapi.SessionOptions{ProjectID: policy.ProjectID, ClientName: "dirigent-issue", ClientVersion: buildinfo.Version})
	if err != nil {
		return err
	}
	defer func() {
		if engine.ExecutionStopped() == nil {
			releaseSession(session)
		}
	}()
	if session.RepositoryFullName() != policy.Repository {
		return errors.New("Rails session changed the configured repository")
	}
	policy, err = effectiveDevelopmentPolicy(policy, session.DevelopmentMode(), session.BranchUpdatePolicy())
	if err != nil {
		return err
	}
	if !policy.Implementation.Enabled {
		return errors.New("issue implementation is disabled by project policy")
	}
	if err := policy.CheckLocal(root); err != nil {
		return err
	}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent"), Setup: policy.Setup, Activity: func(activity workspace.Activity) { _ = engine.RecordWorkspace(activity) }})
	if err != nil {
		return err
	}
	if err := manager.DiscardAttempts(ctx); err != nil {
		return err
	}
	source := githubReadTokenSource(client, policy.ProjectID, policy.Repository)
	token, err := source.Token(ctx)
	if err != nil {
		return err
	}
	provider, err := githubapi.NewIssueProvider("https://api.github.com", token)
	if err != nil {
		return err
	}
	provider.TokenSource = source

	originCommand := exec.Command("git", "-C", root, "remote", "get-url", "origin")
	originBytes, err := originCommand.Output()
	if err != nil {
		return err
	}
	host, err := newIssueAgent(root, policy)
	if err != nil {
		return err
	}
	if err := session.RequestTask(ctx, "issue", number, uuid.NewString()); err != nil {
		return err
	}
	control, err := session.TaskControl(ctx)
	if err != nil {
		return err
	}
	var previous *workerv1.WorkerTaskState
	for i := range control.Tasks {
		if control.Tasks[i].Number == number {
			previous = &control.Tasks[i]
			break
		}
	}
	loop := &issueLoop{provider: provider, repository: policy.Repository, warn: prerequisiteWarning(engine)}
	claim, err := loop.Select(ctx, session, control, number, previous)
	if err != nil {
		return err
	}
	if claim == nil {
		fmt.Fprintln(output, "No implementation started; current issue eligibility and prerequisites are recorded in task history.")
		return nil
	}
	execution, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-execution.Done():
				return
			case <-ticker.C:
				heartbeatCtx, stop := context.WithTimeout(execution, 5*time.Second)
				err := claim.Heartbeat(heartbeatCtx)
				stop()
				if err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	defer func() { cancel(nil); <-heartbeatDone }()

	engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Details: &localengine.TaskDetails{ResourceKind: "issue", ResourceNumber: number, Resource: fmt.Sprintf("issue #%d", number)}})
	runner, err := reconcile.New(reconcile.Options{Root: filepath.Join(root, ".dirigent"), Origin: strings.TrimSpace(string(originBytes)), Workspaces: manager, Provider: provider, Agent: reportProvider(host, engine, claim.ID()), Verify: policy.Verify, PublicationDraft: session.PublicationPolicy().Readiness == workerv1.ProjectPublicationPolicyReadinessDraft, Output: taskOutput{engine: engine, taskID: claim.ID()}, Stage: func(stage, detail string) {
		engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Stage: stage, Message: detail})
		fmt.Fprintln(output, detail)
	}, Confirm: func(preview reconcile.Preview) bool {
		fmt.Fprintf(output, "Prepared %s at %s\nWorkspace: %s\nTitle: %s\n%s\n", preview.Publication.Branch, preview.Publication.HeadSHA, preview.Workspace, preview.Publication.Title, preview.Publication.Body)
		fmt.Fprintln(output, "Type the full commit above to approve publication during this attempt:")
		answer := make(chan string, 1)
		go func() { line, _ := bufio.NewReader(input).ReadString('\n'); answer <- strings.TrimSpace(line) }()
		select {
		case line := <-answer:
			return line == preview.Publication.HeadSHA
		case <-execution.Done():
			return false
		}
	}})
	if err != nil {
		return err
	}
	outcome, err := runner.Run(execution, claim)
	var ineligible *githubapi.IssueIneligible
	if errors.As(err, &ineligible) {
		settled := settledIssueResult(provider, ineligible)
		outcome = settled.Outcome
		outcome.Handoff = &workerapi.Handoff{Summary: outcome.Summary}
		err = claim.Finish(execution, outcome, settled.Revalidator)
	}
	if err != nil {
		state := "failed"
		message := "Supervised implementation needs attention; its next attempt starts from current GitHub state"
		handoff := ""
		category, _ := classifyImplementationFailure(err)
		if category == workerapi.FailureGitHub || category == workerapi.FailureNetwork {
			message = "Implementation provider temporarily unavailable; retry with current provider state"
		}
		if agent := agentFailure(err); agent != nil {
			message = agent.Failure.Message
		}
		if github, ok := githubRequestFailure(err); ok {
			message, handoff = engine.Redact(github.Message), engine.Redact(github.Action)
		}
		if rejected, ok := githubRejection(err); ok {
			message, handoff = engine.Redact(rejected.Failure.Message), engine.Redact(rejected.Failure.Action)
		}
		var human *reconcile.NeedsHuman
		if errors.As(err, &human) {
			state = "blocked"
			if human.Handoff != nil {
				handoff = engine.Redact(human.Handoff.Summary + "; " + human.Handoff.UnresolvedAction)
				message = handoff
			}

		}
		reportCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if execution.Err() != nil && ctx.Err() == nil {
			// Lost coordination is an interrupted lease, not operator cancellation.
			// Let Rails reclaim it; a failed report must not suppress its retry.
			state = "suspended"
		} else if ctx.Err() != nil {
			state = "suspended"
		} else if agent := agentFailure(err); agent != nil && !agent.AvailableAt.IsZero() {
			state = "waiting"
			_, _ = claim.Unavailable(reportCtx, agent.Failure, agent.AvailableAt)
		} else {
			_, _ = claim.Fail(reportCtx, implementationFailure(err, message))
		}
		engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: state, Stage: "handoff", Message: message, Details: &localengine.TaskDetails{Outcome: message, Handoff: handoff}})
		return err
	}
	engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "succeeded", Stage: "handoff", Message: outcome.Handoff.Summary})
	return json.NewEncoder(output).Encode(outcome)
}

func implementationFailure(err error, message string) workerapi.Failure {
	category, code := classifyImplementationFailure(err)
	failure := workerapi.Failure{Category: category, Code: code, Message: message, Stage: "execution"}
	if github, ok := githubRequestFailure(err); ok {
		failure.Action = github.Action
	}
	if rejected, ok := githubRejection(err); ok {
		failure.Action, failure.Permanent = rejected.Failure.Action, true
	}
	if checkout, ok := checkoutFailure(err); ok {
		failure.Action = checkout.Failure.Action
	}
	if agent := agentFailure(err); agent != nil {
		failure.Permanent = agent.Failure.Permanent
	}
	var staged *reconcile.StageError
	if errors.As(err, &staged) {
		failure.Stage = staged.Stage
	}
	var human *reconcile.NeedsHuman
	if errors.As(err, &human) {
		if human.Stage != "" {
			failure.Stage = human.Stage
		}
		failure.Verification = human.Verification
		failure.Action = human.Reason
		if human.Code != "" {
			failure.Code = human.Code
		}
	}
	return failure
}

func classifyImplementationFailure(err error) (workerapi.FailureCategory, string) {
	var human *reconcile.NeedsHuman
	if errors.As(err, &human) {
		return workerapi.FailureNeedsHuman, "implementation_needs_human"
	}
	if agent := agentFailure(err); agent != nil {
		return agent.Failure.Category, agent.Failure.Code
	}
	if rejected, ok := githubRejection(err); ok {
		return rejected.Failure.Category, rejected.Failure.Code
	}
	if checkout, ok := checkoutFailure(err); ok {
		return checkout.Failure.Category, checkout.Failure.Code
	}
	if failure, ok := githubRequestFailure(err); ok {
		return failure.Category, failure.Code
	}
	var httpFailure *githubapi.HTTPFailure
	if errors.As(err, &httpFailure) && httpFailure.Transient {
		return workerapi.FailureGitHub, "implementation_read_unavailable"
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return workerapi.FailureInvalidConfiguration, "implementation_endpoint_not_found"
		}
		if dns.IsTemporary {
			return workerapi.FailureNetwork, "implementation_network_unavailable"
		}
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) {
		return workerapi.FailureNetwork, "implementation_network_unavailable"
	}
	return workerapi.FailureSafetyCheckFailed, "implementation_stopped"
}

type taskOutput struct {
	engine *localengine.Engine
	taskID string
}

func (writer taskOutput) Write(data []byte) (int, error) {
	total := len(data)
	for len(data) > 0 {
		size := len(data)
		if size > 4000 {
			size = 4000
		}
		if err := writer.engine.Emit(localengine.Event{Kind: localengine.Agent, TaskID: writer.taskID, State: "running", Source: localengine.AgentStdout, Message: string(data[:size])}); err != nil {
			return 0, err
		}
		data = data[size:]
	}
	return total, nil
}
