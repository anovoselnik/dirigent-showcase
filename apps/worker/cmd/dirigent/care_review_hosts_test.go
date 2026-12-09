package main

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// orderHost stands in for the provider chain built for one provider order and
// records the agent turns it is asked to run.
type orderHost struct {
	order string
	turns *[]string
}

func (h orderHost) Run(_ context.Context, request agenthost.Request) (agenthost.Result, error) {
	*h.turns = append(*h.turns, request.Mode+"@"+h.order)
	return agenthost.Result{}, errors.New("turn recorded")
}

func TestReviewPassesRunOnTheReviewProviderOrderAndRepairPassesOnTheCareOrder(t *testing.T) {
	care := []controlroot.ProviderPolicy{{Name: "claude", Model: "care-model"}}
	for _, fixture := range []struct {
		name   string
		review []controlroot.ProviderPolicy
		hosts  int
		turns  []string
	}{
		{"distinct review order", []controlroot.ProviderPolicy{{Name: "codex", Model: "review-model"}}, 2, []string{"review@codex/review-model", "care@claude/care-model"}},
		{"default review order", nil, 1, []string{"review@claude/care-model", "care@claude/care-model"}},
		{"review order equal to care", care, 1, []string{"review@claude/care-model", "care@claude/care-model"}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			root := testenv.TempDir(t)
			for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "https://github.com/acme/repo.git"}} {
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git: %v %s", err, out)
				}
			}
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			engine, task, policy := careTaskFixture(t, head)
			policy.Care.Skill = "builtin:babysit-pr"
			policy.Care.Providers = care
			policy.Care.ReviewProviders = fixture.review
			policy.Care.TimeoutSeconds = 60

			var turns []string
			hosts := 0
			previousAgents, previousRun := newCareAgents, runMaintenance
			t.Cleanup(func() { newCareAgents, runMaintenance = previousAgents, previousRun })
			newCareAgents = func(_ string, order []controlroot.ProviderPolicy, _ time.Duration) (agenthost.Host, error) {
				hosts++
				return orderHost{order: order[0].Name + "/" + order[0].Model, turns: &turns}, nil
			}
			// One review pass and one repair pass through the controller the
			// execution built for this task.
			runMaintenance = func(ctx context.Context, c prcare.MaintenanceController, _ *workerapi.TaskAttempt, snapshot githubapi.PullRequestObservation) (workerapi.Outcome, error) {
				if _, err := c.Review.Run(ctx, prcare.ReviewRequest{Snapshot: snapshot}); err == nil {
					t.Fatal("review turn was not run on a host")
				}
				if _, err := c.Care.Run(ctx, prcare.Request{Snapshot: snapshot}); err == nil {
					t.Fatal("repair turn was not run on a host")
				}
				return workerapi.Outcome{Summary: "passes recorded"}, nil
			}

			execute, _, err := newCareExecution(root, policy, engine, nil)
			if err != nil || execute == nil {
				t.Fatalf("care execution: %v", err)
			}
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: base, MergeState: "dirty"}
			if _, err := execute(context.Background(), task, snapshot); err != nil {
				t.Fatal(err)
			}
			if hosts != fixture.hosts || !slices.Equal(turns, fixture.turns) {
				t.Fatalf("hosts=%d turns=%v, want hosts=%d turns=%v", hosts, turns, fixture.hosts, fixture.turns)
			}
		})
	}
}
