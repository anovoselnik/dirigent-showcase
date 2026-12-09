package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func main() {
	if len(os.Args) > 1 {
		configureRuntime(os.Args[1])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configureRuntime(command string) {
	switch command {
	case "start", "engine", "attach", "service":
		// Coordination and rendering have small heaps. More GC workers add
		// overhead here; provider subprocesses retain their own CPU settings.
		if os.Getenv("GOMAXPROCS") == "" && runtime.GOMAXPROCS(0) > 2 {
			runtime.GOMAXPROCS(2)
		}
		if os.Getenv("GOMEMLIMIT") == "" {
			// Engine and UI are separate processes. Leave room for their
			// executable mappings while returning unused runtime memory.
			// This is a soft budget; active work can exceed it to make progress.
			limit := int64(12 << 20)
			if runtime.GOOS == "darwin" {
				// Macs need this headroom to keep idle CPU low while
				// retaining the combined RSS limit.
				limit = 14 << 20
			}
			debug.SetMemoryLimit(limit)
		}
	}
}

func run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "version":
			_, err := fmt.Fprintln(output, buildinfo.Version)
			return err
		case "install", "update", "rollback", "update-check", "compatibility":
			return releaseCommand(ctx, args[0], args[1:], output)
		case "service":
			return serviceCommand(ctx, args[1:], output)
		case "implement":
			return implementIssue(ctx, args[1:], input, output)
		case "login":
			return loginCommand(ctx, args[1:], output)
		case "logout":
			return logoutCommand(ctx, args[1:], output)
		case "start", "engine", "attach", "stop", "pause", "resume", "status", "reconcile", "cancel":
			return engineCommand(ctx, args[0], args[1:], input, output)
		}
	}
	if len(args) > 0 && (args[0] == "setup" || args[0] == "doctor") {
		return repositoryCommand(ctx, args[0], args[1:], input, output)
	}
	if len(args) < 2 || args[0] != "worker" {
		return errors.New("usage: dirigent <login|logout|setup|start|attach|status|pause|resume|reconcile|cancel|stop|service|doctor> [options] or dirigent worker <heartbeat|status> [options]")
	}
	switch args[1] {
	case "heartbeat":
		return heartbeatWorker(ctx, args[2:], output, true)
	case "status":
		return heartbeatWorker(ctx, args[2:], output, false)
	default:
		return errors.New("usage: dirigent <login|logout|setup|start|attach|status|pause|resume|reconcile|cancel|stop|service|doctor> [options] or dirigent worker <heartbeat|status> [options]")
	}
}

func classifyObservationFailure(err error) (workerapi.FailureCategory, string) {
	if failure, ok := githubRequestFailure(err); ok {
		return failure.Category, failure.Code
	}
	if errors.Is(err, githubapi.ErrStaleResource) {
		return workerapi.FailureProvider, "stale_observed_baseline"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return workerapi.FailureNetwork, "observation_cancelled"
	}
	return workerapi.FailureGitHub, "observation_failed"
}

// observationFailure reports a rejected GitHub request with its bounded cause
// and next step; other observation failures keep the supplied message.
func observationFailure(err error, message string) *scheduler.ExecutionFailure {
	if failure, ok := githubRequestFailure(err); ok {
		return &scheduler.ExecutionFailure{Cause: err, Failure: failure}
	}
	category, code := classifyObservationFailure(err)
	return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: category, Code: code, Message: message}}
}

func boundedFailureMessage(err error) string {
	const maximumBytes = 1000
	message := err.Error()
	if len(message) <= maximumBytes {
		return message
	}
	return message[:maximumBytes-3] + "..."
}

func observationOutcome(observation githubapi.PullRequestObservation) workerapi.Outcome {
	checkResult := workerapi.EvidencePassed
	if observation.Checks.Failed > 0 {
		checkResult = workerapi.EvidenceFailed
	} else if observation.Checks.Pending > 0 {
		checkResult = workerapi.EvidenceWarning
	}
	reviewResult := workerapi.EvidenceInformational
	if observation.Reviews.ChangesRequested > 0 {
		reviewResult = workerapi.EvidenceWarning
	} else if observation.Reviews.Approved > 0 {
		reviewResult = workerapi.EvidencePassed
	}
	mergeResult := workerapi.EvidenceInformational
	if observation.Mergeable != nil && !*observation.Mergeable {
		mergeResult = workerapi.EvidenceWarning
	} else if observation.Mergeable != nil && *observation.Mergeable {
		mergeResult = workerapi.EvidencePassed
	}
	duration := observation.CompletedAt.Sub(observation.StartedAt)
	return workerapi.Outcome{
		Summary: fmt.Sprintf("Observed pull request #%d at %s", observation.Number, shortSHA(observation.HeadSHA)),
		Evidence: []workerapi.Evidence{
			{Kind: workerapi.EvidenceObservation, Result: workerapi.EvidencePassed, Summary: fmt.Sprintf("Head %s targets %s at %s", shortSHA(observation.HeadSHA), observation.BaseRef, shortSHA(observation.BaseSHA)), Reference: observation.HeadSHA},
			{Kind: workerapi.EvidenceCheck, Result: checkResult, Summary: fmt.Sprintf("Checks: %d successful, %d failed, %d pending, %d skipped", observation.Checks.Successful, observation.Checks.Failed, observation.Checks.Pending, observation.Checks.Skipped)},
			{Kind: workerapi.EvidenceReview, Result: reviewResult, Summary: fmt.Sprintf("Reviews: %d approved, %d changes requested, %d commented, %d dismissed", observation.Reviews.Approved, observation.Reviews.ChangesRequested, observation.Reviews.Commented, observation.Reviews.Dismissed)},
			{Kind: workerapi.EvidenceObservation, Result: mergeResult, Summary: fmt.Sprintf("Merge state: %s", observation.MergeState)},
		},
		Handoff: &workerapi.Handoff{Summary: fmt.Sprintf("Current GitHub state captured for pull request #%d", observation.Number)},
		PullRequestObservation: &workerapi.PullRequestObservation{
			HeadSHA:    observation.HeadSHA,
			BaseSHA:    observation.BaseSHA,
			BaseRef:    observation.BaseRef,
			Draft:      observation.Draft,
			Fork:       observation.Fork,
			Mergeable:  observation.Mergeable,
			MergeState: observation.MergeState,
			Checks: workerapi.PullRequestCheckSummary{
				Total: observation.Checks.Total, Successful: observation.Checks.Successful,
				Failed: observation.Checks.Failed, Pending: observation.Checks.Pending, Skipped: observation.Checks.Skipped,
			},
			Reviews: workerapi.PullRequestReviewSummary{
				Total: observation.Reviews.Total, Approved: observation.Reviews.Approved,
				ChangesRequested: observation.Reviews.ChangesRequested, Commented: observation.Reviews.Commented,
				Dismissed: observation.Reviews.Dismissed,
			},
			StartedAt: observation.StartedAt, CompletedAt: observation.CompletedAt, Duration: duration,
		},
	}
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func heartbeatWorker(ctx context.Context, args []string, output io.Writer, workerStartup bool) error {
	// One bounded exchange: an unresponsive coordinator cannot hang the command.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	flags := flag.NewFlagSet("heartbeat", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	options := addConnectionFlags(flags)
	clientName := flags.String("client-name", "dirigent-go", "worker client name")
	clientVersion := flags.String("client-version", buildinfo.Version, "worker client version")
	healthState := flags.String("health-state", "idle", "idle, busy, or degraded")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := options.validate(); err != nil {
		return err
	}
	state := workerv1.HealthState(*healthState)
	if !state.Valid() {
		return errors.New("health state must be idle, busy, or degraded")
	}

	client, _, err := signedInClient(*options.apiOrigin)
	if err != nil {
		return err
	}
	sessionOptions := workerapi.SessionOptions{
		ProjectID:     *options.projectID,
		ClientName:    *clientName,
		ClientVersion: *clientVersion,
	}
	var session *workerapi.Session
	if workerStartup {
		engine, openErr := localengine.OpenOneShot(fmt.Sprintf("%s/%d", *options.apiOrigin, *options.projectID))
		if openErr != nil {
			return openErr
		}
		defer engine.Close()
		ctx = engine.ExecutionContext(ctx)
		session, err = engine.Register(ctx, client, sessionOptions)
	} else {
		session, err = client.OpenSession(ctx, sessionOptions)
	}

	if err != nil {
		return err
	}
	if workerStartup {
		defer releaseSession(session)
		if err := session.Heartbeat(ctx, state); err != nil {
			return err
		}
	}
	status := session.CoordinatorStatus()
	if status == nil {
		_, err = fmt.Fprintln(output, "Worker health accepted by Dirigent.")
		return err
	}
	_, err = fmt.Fprintf(
		output,
		"Coordinator %s; webhook delivery %s; repository monitoring %s: %s\n",
		status.Connectivity,
		status.WebhookDelivery,
		status.RepositoryMonitoring,
		status.Detail,
	)
	return err
}

type connectionFlags struct {
	apiOrigin *string
	projectID *int64
}

func addConnectionFlags(flags *flag.FlagSet) connectionFlags {
	return connectionFlags{
		apiOrigin: flags.String("api-origin", "", "Dirigent Rails origin"),
		projectID: flags.Int64("project-id", 0, "Dirigent project ID"),
	}
}

func (options connectionFlags) validate() error {
	if *options.apiOrigin == "" || *options.projectID < 1 {
		return errors.New("--api-origin and a positive --project-id are required")
	}
	return nil
}

func releaseSession(session *workerapi.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = session.Release(ctx)
}
