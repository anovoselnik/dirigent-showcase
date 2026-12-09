package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
	"github.com/google/uuid"
)

func engineCommand(ctx context.Context, command string, args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	detach := flags.Bool("detach", false, "start a detached engine")
	headless := flags.Bool("headless", false, "alias for --foreground")
	foreground := flags.Bool("foreground", false, "run the engine in the foreground")
	plain := flags.Bool("plain", false, "print health and JSON activity instead of the TUI")
	kind := flags.String("kind", "", "resource kind: repository, issue, pull_request")
	number := flags.Int64("number", 0, "issue or pull request number")
	cursor := flags.Uint64("cursor", 0, "resume local activity after this cursor")
	if err := flags.Parse(args); err != nil {
		return err
	}
	*headless = *headless || *foreground
	positionalOK := flags.NArg() == 0
	if command == "cancel" {
		positionalOK = flags.NArg() == 1
	}
	if (*kind != "" || *number != 0) && command != "reconcile" {
		return errors.New("resource flags require reconcile")
	}
	if command == "reconcile" && ((*kind != "repository" && *kind != "issue" && *kind != "pull_request") || (*kind == "repository" && *number != 0) || (*kind != "repository" && *number < 1)) {
		return errors.New("use reconcile --kind <repository|issue|pull_request> [--number N]")
	}
	if (*plain && command != "start" && command != "attach") || !positionalOK || (*detach && *headless) || (command != "start" && (*detach || *headless)) || (command != "attach" && *cursor != 0) {
		return errors.New("invalid engine options; use start [--foreground|--detach], attach [--plain] [--cursor N], status, pause, resume, or stop")
	}
	root, err := controlroot.Discover(".")
	if err != nil {
		return err
	}
	control := filepath.Join(root, ".dirigent")
	policy, err := controlroot.Load(root)
	if err != nil {
		return err
	}
	control, err = localengine.ProjectRoot(projectKey(policy), control)
	if err != nil {
		return err
	}
	if command != "engine" && control != filepath.Join(root, ".dirigent") {
		root = filepath.Dir(control)
	}
	if command == "engine" {
		return runEngine(ctx, root, output)
	}
	response, probeErr := localengine.Call(ctx, control, localengine.Request{Version: 1, Method: "health"})
	if command == "status" {
		if probeErr == nil {
			return printHealth(output, *response.Snapshot)
		}
		if !engineAbsent(probeErr) {
			return probeErr
		}
		fmt.Fprintln(output, "Repository engine is stopped.")
		return repositoryCommand(ctx, "status", nil, input, output)
	}
	if command == "start" {
		if probeErr != nil {
			if !engineAbsent(probeErr) {
				return probeErr
			}
			if *headless {
				return runEngine(ctx, root, output)
			}
			if err := startDetached(ctx, root); err != nil {
				if !errors.Is(err, localengine.ErrAlreadyRunning) {
					return err
				}
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				ticker := time.NewTicker(25 * time.Millisecond)
				defer ticker.Stop()
				for {
					if _, probeErr := localengine.Call(ctx, control, localengine.Request{Version: localengine.ProtocolVersion, Method: "health"}); probeErr == nil {
						break
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-deadline.C:
						return err
					case <-ticker.C:
					}
				}
			}
		} else if *headless {
			return printHealth(output, *response.Snapshot)
		}
		manager, err := repositoryLoginManager(root)
		if err != nil {
			return err
		}
		if err := manager.Start(ctx); err != nil {
			return fmt.Errorf("engine running, but login supervision could not start: %w", err)
		}
		if !*plain {
			fmt.Fprintln(output, "Repository engine is running detached.")
			return nil
		}
		command = "attach"
	}
	if command == "attach" {
		if in, out, ok := terminalFiles(input, output); ok && !*plain {
			return attachTerminal(ctx, control, in, out, *cursor)
		}
		response, err := localengine.Call(ctx, control, localengine.Request{Version: 1, Method: "health"})
		if err != nil {
			return fmt.Errorf("attach failed; run dirigent start: %w", err)
		}
		if err := printHealth(output, *response.Snapshot); err != nil {
			return err
		}
		if *cursor == 0 {
			*cursor = response.Snapshot.Cursor
		}
		stream, err := localengine.Subscribe(ctx, control, *cursor)
		if err != nil {
			return err
		}
		defer stream.Close()
		for {
			event, err := stream.Next()
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				var reset *localengine.CursorResetError
				if errors.As(err, &reset) {
					if err := printHealth(output, reset.Snapshot); err != nil {
						return err
					}
					continue
				}
				return err
			}
			if err := json.NewEncoder(output).Encode(event); err != nil {
				return err
			}
		}
	}
	if command == "stop" || command == "pause" || command == "resume" || command == "cancel" || command == "reconcile" {
		request := localengine.Request{Version: localengine.ProtocolVersion, Method: command, ResourceKind: *kind, ResourceNumber: *number}
		if command == "cancel" {
			request.TaskID = flags.Arg(0)
		}
		if command == "reconcile" {
			request.RequestID = uuid.NewString()
		}
		if _, err := localengine.Call(ctx, control, request); err != nil {
			return err
		}
		if command == "stop" {
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			timeout := time.NewTimer(10 * time.Second)
			defer timeout.Stop()
			for {
				_, err := localengine.Call(ctx, control, localengine.Request{Version: 1, Method: "health"})
				if engineAbsent(err) {
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timeout.C:
					return errors.New("engine is still stopping; inspect dirigent status")
				case <-ticker.C:
				}
			}
		}
		_, err := fmt.Fprintf(output, "Engine %s completed.\n", command)
		return err
	}
	return errors.New("unknown local engine command")
}
func engineAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}
func printHealth(output io.Writer, snapshot localengine.Snapshot) error {
	_, err := fmt.Fprintf(output, "%s: %s; PID %d; paused=%t; cursor=%d; uptime=%s; %s\n", snapshot.Repository, snapshot.State, snapshot.PID, snapshot.Paused, snapshot.Cursor, time.Since(snapshot.StartedAt).Round(time.Second), snapshot.Detail)
	if err == nil {
		_, err = fmt.Fprintf(output, "Version %s; update %s\n", snapshot.Health.Version, snapshot.Health.Update)
	}
	if err == nil && snapshot.Health.Providers != "" {
		_, err = fmt.Fprintf(output, "Providers: %s\n", snapshot.Health.Providers)
	}
	return err
}

// engineStartup is one line on the detached engine's readiness pipe: a
// startup step the engine has begun, with how long that step may take, or the
// startup outcome.
type engineStartup struct {
	Step           string `json:"step,omitempty"`
	BudgetSeconds  int    `json:"budget_seconds,omitempty"`
	Ready          bool   `json:"ready,omitempty"`
	Error          string `json:"error,omitempty"`
	AlreadyRunning bool   `json:"already_running,omitempty"`
}

// startupStepBudget bounds each startup step that names no longer budget.
const startupStepBudget = 20 * time.Second

// developerEnvironmentBudget covers the login shell probe plus the gh token
// and provider login reads that follow it.
const developerEnvironmentBudget = devenv.ProbeTimeout + 20*time.Second

const developerEnvironmentStep = "reading the developer's environment from the login shell"

// startDetached uses a private inherited readiness pipe, not a PID polling race.
// The engine names each startup step on the pipe with that step's budget, so a
// slow step such as the login shell probe extends the wait, and a start that
// does not complete names the step it was waiting on.
func startDetached(ctx context.Context, root string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	cmd := exec.Command(binary, "engine")
	cmd.Dir = root
	cmd.ExtraFiles = []*os.File{writer}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		writer.Close()
		return err
	}
	writer.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	done := make(chan struct{})
	defer close(done)
	updates := make(chan engineStartup)
	go func() {
		defer close(updates)
		decoder := json.NewDecoder(reader)
		for {
			var update engineStartup
			if decoder.Decode(&update) != nil {
				return
			}
			select {
			case updates <- update:
			case <-done:
				return
			}
		}
	}()
	step, budget := "starting the engine process", startupStepBudget
	timer := time.NewTimer(budget)
	defer timer.Stop()
	stop := func() error {
		cmd.Process.Kill()
		select {
		case err := <-exited:
			return err
		case <-time.After(5 * time.Second):
			return errors.New("engine did not exit after kill")
		}
	}
	for {
		select {
		case update, ok := <-updates:
			if !ok {
				// The engine closes the pipe only after reporting an outcome,
				// so a pipe closed without one means the engine is exiting.
				var exit error
				select {
				case exit = <-exited:
				case <-time.After(5 * time.Second):
					exit = stop()
				}
				if exit == nil {
					exit = errors.New("exit status 0")
				}
				return fmt.Errorf("engine exited while %s (%v); inspect .dirigent/logs", step, exit)
			}
			switch {
			case update.AlreadyRunning:
				return fmt.Errorf("detached engine failed: %w", localengine.ErrAlreadyRunning)
			case update.Error != "":
				return fmt.Errorf("detached engine failed while %s: %s", step, update.Error)
			case update.Ready:
				return nil
			case update.Step != "":
				step, budget = update.Step, time.Duration(update.BudgetSeconds)*time.Second
				if budget <= 0 {
					budget = startupStepBudget
				}
				timer.Reset(budget)
			}
		case <-ctx.Done():
			stop()
			return ctx.Err()
		case <-timer.C:
			stop()
			return fmt.Errorf("engine startup timed out after %s while %s; the engine was stopped; inspect .dirigent/logs", budget, step)
		}
	}
}

func runEngine(ctx context.Context, root string, output io.Writer) error {
	return runEngineMode(ctx, root, output, false)
}

func runEngineMode(ctx context.Context, root string, output io.Writer, service bool) (result error) {
	var ready *os.File
	if len(os.Args) > 1 && os.Args[1] == "engine" {
		ready = os.NewFile(3, "engine-ready")
	}
	var engine *localengine.Engine
	report := func(err error) {
		if ready != nil {
			update := engineStartup{Ready: err == nil, AlreadyRunning: errors.Is(err, localengine.ErrAlreadyRunning)}
			if err != nil {
				update.Error = err.Error()
			}
			json.NewEncoder(ready).Encode(update)
			ready.Close()
			ready = nil
		}
	}
	// step names the startup step that begins now, on the readiness pipe and,
	// once the engine is open, in the activity log.
	step := func(name string, budget time.Duration) {
		if ready != nil {
			json.NewEncoder(ready).Encode(engineStartup{Step: name, BudgetSeconds: int(budget / time.Second)})
		}
		if engine != nil {
			_ = engine.Emit(localengine.Event{Kind: localengine.Worker, State: "starting", Message: "Startup: " + name})
		}
	}
	started := false
	defer func() { report(result) }()
	step("loading the project configuration and machine login", startupStepBudget)
	policy, err := controlroot.Load(root)
	if err != nil {
		return err
	}
	if err := policy.CheckDependencies(root); err != nil {
		return err
	}
	client, login, err := signedInClient(policy.APIOrigin)
	if err != nil {
		return err
	}

	step("opening the coordinator session", startupStepBudget)
	session, err := openStartupSession(ctx, client, workerapi.SessionOptions{ProjectID: policy.ProjectID, ClientName: "dirigent-policy", ClientVersion: buildinfo.Version}, service, output, 20*time.Second)
	if err != nil {
		return err
	}
	if session.RepositoryFullName() != policy.Repository {
		return errors.New("repository binding mismatch")
	}
	policy, err = effectiveDevelopmentPolicy(policy, session.DevelopmentMode(), session.BranchUpdatePolicy())
	if err != nil {
		return err
	}
	step("opening the local engine", startupStepBudget)
	engine, err = localengine.Open(localengine.Options{ProjectKey: projectKey(policy), RespectStop: service, Root: filepath.Join(root, ".dirigent"), Repository: policy.Repository, Secrets: machineSecrets(login)})
	if err != nil {
		return err
	}
	defer engine.Close()
	defer func() {
		if !started && result != nil {
			_ = engine.Emit(localengine.Event{Kind: localengine.Worker, State: "startup_failed", Message: result.Error()})
		}
	}()
	ctx = engine.ExecutionContext(ctx)
	// The login shell can be slow, for example while a version manager waits
	// for its lock; the activity entry makes a hang here visible.
	step(developerEnvironmentStep, developerEnvironmentBudget)
	engine.AddSecrets(developerSecrets(ctx, root)...)
	step("cleaning abandoned task attempts", startupStepBudget)
	_ = engine.Emit(localengine.Event{Kind: localengine.Worker, State: "recovering", Message: "Cleaning abandoned task attempts before fresh pickup"})
	workspaces, err := workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent")})
	if err != nil {
		return err
	}
	if err := workspaces.DiscardAttempts(ctx); err != nil {
		return fmt.Errorf("task scratch cleanup failed: %w", err)
	}
	step("registering the engine session with the coordinator", startupStepBudget)
	execution, err := openEngineSession(ctx, client, engine, engineSessionOptions(policy))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	releaseOnStartupFailure := true
	defer func() {
		if releaseOnStartupFailure && engine.ExecutionStopped() == nil {
			releaseSession(execution)
		}
	}()
	worker, err := newEngineScheduler(client, policy, engine, root, *session.PublicationPolicy())
	if err != nil {
		return err
	}
	worker.UseSession(execution)
	releaseOnStartupFailure = false
	started = true
	report(nil)
	fmt.Fprintln(output, "Repository engine started; local control socket is ready.")
	worker.SetUpdateStatus(releaseStatus(ctx))
	return worker.Run(ctx)
}

// engineSecrets are redacted from the journal: the machine login, provider
// tokens and logins, and GitHub tokens.
func engineSecrets(ctx context.Context, root string, dirigentSecrets ...string) []string {
	return append(machineSecrets(dirigentSecrets...), developerSecrets(ctx, root)...)
}

// machineSecrets are known without starting a shell: Dirigent's own
// credentials and the tokens in the engine's environment.
func machineSecrets(dirigentSecrets ...string) []string {
	secrets := append([]string{}, dirigentSecrets...)
	if value := os.Getenv(githubapi.TokenEnvironmentVariable); value != "" {
		secrets = append(secrets, value)
	}
	return append(secrets, devenv.Secrets(os.Environ())...)
}

// developerSecrets are found through the developer's environment.
// Commands and agent turns run with that environment and home, which can
// export tokens the engine's own environment lacks and can read the gh login,
// so their output can contain any of these. Provider logins are read where
// that environment's providers keep them.
func developerSecrets(ctx context.Context, root string) []string {
	var secrets []string
	environment, err := devenv.Environment(ctx, root, devenv.Task{})
	if err == nil {
		secrets = append(secrets, devenv.Secrets(environment)...)
		secrets = append(secrets, devenv.GHToken(ctx, environment)...)
	} else {
		environment = os.Environ()
	}
	for _, provider := range []string{"claude", "codex"} {
		login := agenthost.LoginFile(provider, environment)
		if login != "" && !filepath.IsAbs(login) {
			login = filepath.Join(root, login)
		}
		secrets = append(secrets, agenthost.LoginSecrets(login)...)
	}
	return secrets
}

func newEngineScheduler(client *workerapi.Client, policy controlroot.Policy, engine *localengine.Engine, root string, publication workerv1.ProjectPublicationPolicy) (*scheduler.Scheduler, error) {
	options, err := engineSchedulerOptions(client, policy, engine, root, publication)
	if err != nil {
		return nil, err
	}
	options.DevelopmentMode = policy.DevelopmentMode
	return scheduler.New(options)
}

func engineSessionOptions(policy controlroot.Policy) workerapi.SessionOptions {
	return workerapi.SessionOptions{ProjectID: policy.ProjectID, ClientName: "dirigent-engine", ClientVersion: buildinfo.Version}
}

func engineSchedulerOptions(client *workerapi.Client, policy controlroot.Policy, engine *localengine.Engine, root string, publication workerv1.ProjectPublicationPolicy) (scheduler.Options, error) {
	options := scheduler.Options{
		Engine: engine, Client: client, Repository: policy.Repository, Session: engineSessionOptions(policy), Publication: publication,
	}
	observer, err := githubapi.NewObserverWithTokenSource("https://api.github.com", githubReadTokenSource(client, policy.ProjectID, policy.Repository))
	if err != nil {
		return options, err
	}
	care, careStatus, err := newCareExecution(root, policy, engine, observer)
	if err != nil {
		return options, err
	}
	options.Degraded = careStatus
	options.Providers = installations.String
	options.ProbeAuthentication = func(ctx context.Context, provider string) error {
		return probeAuthentication(ctx, provider)
	}
	options.ExecutionBlocker = func() string {
		if policy.Care.Mode != "maintenance" {
			return "none"
		}
		if _, err := controlroot.ResolveSkills(root, []string{policy.Care.Skill, policy.Care.ReviewSkillBinding()}); err != nil {
			return "care_skill_missing"
		}
		if controlroot.CheckMaintenanceEvidence(root, policy.Repository, policy.Care.Maintenance) != nil {
			return "maintenance_evidence_missing"
		}
		return "none"
	}
	publicationDraft := publication.Readiness == workerv1.ProjectPublicationPolicyReadinessDraft
	issue, err := newAutomaticIssueExecution(root, policy, engine, client, publicationDraft)
	if err != nil {
		return options, err
	}
	if issue != nil {
		options.NextIssue = issue.Next
		options.IssuePending = issue.Pending
		options.WakeIssues = issue.Wake
		options.ExecuteIssue = issue.execute
	}
	prerequisites, err := githubapi.NewIssueProvider("https://api.github.com", "controller-managed")
	if err != nil {
		return options, err
	}
	prerequisites.TokenSource = githubReadTokenSource(client, policy.ProjectID, policy.Repository)
	careLoop := &careLoop{observer: observer, prerequisites: prerequisites, repository: policy.Repository}
	options.NextCare, options.WakeCare, options.CarePending = careLoop.Next, careLoop.Wake, careLoop.Pending
	options.Observe = func(ctx context.Context, session *workerapi.Session, control *workerv1.TaskControl) error {
		repositoryHints := []workerv1.RepositoryEventHint{}
		if control.Events != nil {
			for _, hint := range *control.Events {
				if hint.ResourceKind == "repository" {
					repositoryHints = append(repositoryHints, hint)
				}
			}
		}
		if issue == nil && control.Events != nil {
			ignored := []workerv1.RepositoryEventHint{}
			for _, hint := range *control.Events {
				if hint.ResourceKind == "issue" {
					ignored = append(ignored, hint)
				}
			}
			if err := session.ConsumeEvents(ctx, ignored); err != nil {
				return err
			}
		}
		refresh := len(repositoryHints) > 0
		if issue != nil {
			if err := issue.inventory(ctx, control, refresh || !time.Now().Before(issue.nextObservation)); err != nil {
				return err
			}
		}
		if err := careLoop.inventory(ctx, refresh || !time.Now().Before(careLoop.nextObservation)); err != nil {
			return err
		}
		return session.ConsumeEvents(ctx, repositoryHints)
	}
	execute := prExecution(policy, engine, observer, care)
	options.Execute = func(ctx context.Context, claim *workerapi.TaskAttempt) (scheduler.Result, error) {
		if err := policy.CheckUnchanged(root); err != nil {
			return scheduler.Result{}, err
		}
		return execute(ctx, claim)
	}
	return options, nil
}

func prExecution(policy controlroot.Policy, engine *localengine.Engine, observer *githubapi.Observer, care careExecution) func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
	execute := observePullRequest(policy, engine, observer, care)
	return func(ctx context.Context, claim *workerapi.TaskAttempt) (scheduler.Result, error) {
		result, err := execute(ctx, claim)
		if err != nil {
			return result, settlingFailure(claim, err)
		}
		if revalidator := result.Revalidator; revalidator != nil {
			result.Revalidator = workerapi.RevalidatorFunc(func(ctx context.Context, target workerapi.ResourceTarget) error {
				return settlingFailure(claim, revalidator.Revalidate(ctx, target))
			})
		}
		return result, nil
	}
}

// settlingFailure turns a baseline change during the first care pass of a PR
// this worker just published into an immediate re-observation. Later passes
// keep the stale-baseline failure.
func settlingFailure(claim *workerapi.TaskAttempt, err error) error {
	var failure *scheduler.ExecutionFailure
	stale := errors.Is(err, githubapi.ErrStaleResource) || errors.As(err, &failure) && failure.Failure.Code == "stale_observed_baseline"
	if !claim.SettlingPublication || !stale {
		return err
	}
	return &scheduler.ExecutionFailure{Cause: err, Reobserve: true, Failure: workerapi.Failure{Message: publicationSettlingReason}}
}

func observePullRequest(policy controlroot.Policy, engine *localengine.Engine, observer *githubapi.Observer, care careExecution) func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
	return func(ctx context.Context, claim *workerapi.TaskAttempt) (scheduler.Result, error) {
		_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Stage: "observe"})
		observe := observer.Observe
		if policy.Care.Mode == "maintenance" {
			observe = observer.ObserveCurrent
		}
		observation, err := observe(ctx, claim.Target())
		if unavailable, ok := githubUnavailable(err); ok {
			return scheduler.Result{}, unavailable
		}
		if err != nil {
			return scheduler.Result{}, observationFailure(err, boundedFailureMessage(err))
		}
		_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Stage: "verify", Details: &localengine.TaskDetails{Head: observation.HeadSHA}})
		outcome := observationOutcome(observation)
		if policy.Care.Mode == "maintenance" && observation.Checks.Pending > 0 {
			outcome.Handoff = nil
		}
		var ciBlocker *workerapi.Handoff
		if observation.Checks.Failed > 0 {
			ciBlocker, err = observer.CIBillingBlocker(ctx, claim.Target(), observation.CheckDetails)
			if err != nil {
				return scheduler.Result{}, pullRequestFailure(err)
			}
		}
		if care != nil && ciBlocker == nil {
			cared, err := care(ctx, claim, observation)
			if err != nil {
				return scheduler.Result{}, err
			}
			cared.PullRequestObservation = outcome.PullRequestObservation
			outcome = cared
		}
		if ciBlocker != nil {
			outcome.Summary = ciBlocker.Summary
			outcome.Handoff = ciBlocker
			outcome.MergeReadiness = nil
		}
		stale := ""
		if outcome.MergeReadiness != nil {
			stale, err = revalidateReadiness(ctx, observer, claim, observation)
			if err != nil {
				return scheduler.Result{}, pullRequestFailure(err)
			}
		}
		for _, check := range observation.CheckDetails {
			if len(outcome.Evidence) >= 10 {
				break
			}
			conclusion := check.Status
			if check.Conclusion != nil {
				conclusion = *check.Conclusion
			}
			switch conclusion {
			case "queued", "in_progress", "completed", "waiting", "pending", "requested", "success", "failure", "neutral", "cancelled", "skipped", "timed_out", "action_required", "stale":
			default:
				conclusion = "unknown"
			}
			outcome.Evidence = append(outcome.Evidence, workerapi.Evidence{Kind: workerapi.EvidenceCheck, Result: workerapi.EvidenceInformational, Summary: fmt.Sprintf("Check %d: %s", check.ID, conclusion), Reference: fmt.Sprintf("https://github.com/%s/runs/%d", policy.Repository, check.ID)})
		}
		waiting, reason := settleCare(observation, &outcome, stale)
		if claim.SettlingPublication && stale != "" && reason == stale {
			waiting, reason = time.Now(), publicationSettlingReason
		}
		return scheduler.Result{WaitUntil: waiting, WaitReason: reason, Outcome: outcome, Revalidator: workerapi.RevalidatorFunc(func(ctx context.Context, target workerapi.ResourceTarget) error {
			validate := observer.Revalidate
			if care != nil {
				validate = func(ctx context.Context, target workerapi.ResourceTarget) error {
					if outcome.EffectApplied {
						head := observation.HeadSHA
						if outcome.EffectHead != "" {
							head = outcome.EffectHead
						}
						return observer.RevalidateCareHead(ctx, target, head, observation.BaseSHA)
					}
					return observer.RevalidateCare(ctx, target, observation.HeadSHA, observation.BaseSHA)
				}
			}
			if err := validate(ctx, target); err != nil {
				if unavailable, ok := githubUnavailable(err); ok {
					return unavailable
				}
				return observationFailure(err, "Resource verification failed")
			}
			err := consideredFeedbackCurrent(ctx, outcome, func(ctx context.Context) (githubapi.FeedbackContext, error) {
				return observer.FeedbackContext(ctx, target, claim.CarePolicy().BotLogins)
			})
			if unavailable, ok := githubUnavailable(err); ok {
				return unavailable
			}
			if err != nil {
				return observationFailure(err, "Feedback the care pass considered changed; reviewing the PR again")
			}
			return nil
		})}, nil
	}
}

// consideredFeedbackCurrent keeps a care conclusion from being reported after
// the feedback it reasoned about changed: a new or edited review, comment or
// thread care would act on, or a human answer to its guidance request. A pass
// that applied an effect changed that feedback itself, and its published head
// is fenced instead. Activity care would not act on changes nothing here.
func consideredFeedbackCurrent(ctx context.Context, outcome workerapi.Outcome, read func(context.Context) (githubapi.FeedbackContext, error)) error {
	if outcome.ConsideredFeedback == "" || outcome.EffectApplied {
		return nil
	}
	current, err := read(ctx)
	if err != nil {
		return err
	}
	if current.Considered() != outcome.ConsideredFeedback {
		return githubapi.ErrStaleResource
	}
	return nil
}

// A merge-ready PR is handed to humans. New activity wakes it earlier; the slow
// recheck only covers review or check changes that produced no repository hint.
const readyRecheck = 15 * time.Minute

// revalidateReadiness reads checks, reviews, selection, policy and prerequisites
// again immediately before a ready outcome is reported. A changed fact is a
// normal wait for a fresh pass, never an announcement for the observed head.
func revalidateReadiness(ctx context.Context, observer *githubapi.Observer, claim *workerapi.TaskAttempt, observation githubapi.PullRequestObservation) (staleReason string, err error) {
	refreshCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = observer.RevalidateReadiness(refreshCtx, claim.Target(), observation.HeadSHA, observation.BaseSHA)
	if err == nil && claim.CheckCurrent != nil {
		err = claim.CheckCurrent(refreshCtx)
	}
	var blocked *githubapi.IssueBlocked
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, githubapi.ErrStaleResource):
		return "PR head, checks or reviews changed before readiness was reported; rechecking current facts", nil
	case errors.As(err, &blocked), errors.Is(err, githubapi.ErrMaintenanceAuthority):
		return "Waiting for PR authority or prerequisites: " + err.Error(), nil
	}
	return "", err
}

// settleCare chooses the next check for a complete care outcome and withdraws
// its merge readiness unless the observed head is settled and current: blocked
// outcomes, pending CI, fresh effects and stale facts never announce.
func settleCare(observation githubapi.PullRequestObservation, outcome *workerapi.Outcome, stale string) (time.Time, string) {
	switch {
	case outcome.Handoff != nil && outcome.Handoff.UnresolvedAction != "":
		outcome.MergeReadiness = nil
		return time.Time{}, ""
	case observation.Checks.Pending > 0 || outcome.EffectApplied:
		outcome.MergeReadiness = nil
		return time.Now().Add(45 * time.Second), "Waiting for current-head CI checks"
	case stale != "":
		outcome.MergeReadiness = nil
		return time.Now().Add(time.Minute), stale
	case outcome.MergeReadiness != nil:
		return time.Now().Add(readyRecheck), fmt.Sprintf("Merge-ready at %.12s; waiting for a human merge decision", outcome.MergeReadiness.HeadSHA)
	}
	return time.Now().Add(time.Minute), "Waiting for PR checks or human review"
}

func projectKey(policy controlroot.Policy) string {
	return fmt.Sprintf("%s/%d", policy.APIOrigin, policy.ProjectID)
}

func openEngineSession(ctx context.Context, client *workerapi.Client, engine *localengine.Engine, options workerapi.SessionOptions) (*workerapi.Session, error) {
	return engine.Register(ctx, client, options)
}
