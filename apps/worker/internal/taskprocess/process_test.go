package taskprocess_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
)

func TestCancellationKillsProcessGroupAndPreservesWorkspace(t *testing.T) {
	workspace := t.TempDir()
	evidence := filepath.Join(workspace, "evidence")
	if err := os.WriteFile(evidence, []byte("unpushed work"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.Command("sh", "-c", `trap '' TERM; sh -c 'trap "" TERM; echo $$ > child.pid; while :; do sleep 1; done' & wait`)
	cmd.Dir = workspace
	done := make(chan error, 1)
	go func() { done <- taskprocess.Run(ctx, cmd) }()
	deadline := time.Now().Add(3 * time.Second)
	var child int
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(workspace, "child.pid"))
		if err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			if child > 0 {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if child == 0 {
		t.Fatal("child did not start")
	}
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("process tree cancellation exceeded two seconds")
	}
	// Signal delivery to the children may finish just after the leader is
	// reaped. Observe their exit within the same two-second cancellation budget.
	for {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(child) + "/stat")
		if err == nil && (strings.Contains(string(data), ") Z ") || strings.Contains(string(data), ") X ")) {
			break
		}
		if err != nil && syscall.Kill(child, 0) == syscall.ESRCH {
			break
		}
		if time.Since(start) >= 2*time.Second {
			t.Fatalf("child still alive after cancellation budget: %s", data)
		}
		time.Sleep(time.Millisecond)
	}
	if data, err := os.ReadFile(evidence); err != nil || string(data) != "unpushed work" {
		t.Fatal("workspace changed")
	}
}

func TestCancellationGivesChildrenCleanupGraceAfterLeaderExits(t *testing.T) {
	workspace := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.Command("sh", "-c", `trap 'exit 0' TERM; sh -c 'trap "sleep 0.2; touch cleaned; exit 0" TERM; touch ready; while :; do sleep 0.01; done' & wait`)
	cmd.Dir = workspace
	done := make(chan error, 1)
	go func() { done <- taskprocess.Run(ctx, cmd) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(workspace, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child not ready")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("termination timed out")
	}
	if _, err := os.Stat(filepath.Join(workspace, "cleaned")); err != nil {
		t.Fatal("child cleanup was killed early", err)
	}
}

// A descendant that keeps the output pipe open past the leader's exit must
// neither replace the leader's exit status nor survive the run.
func TestLeaderExitStatusSurvivesADescendantHoldingTheOutputPipe(t *testing.T) {
	for _, status := range []int{0, 3} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			workspace := t.TempDir()
			var output strings.Builder
			cmd := exec.Command("sh", "-c", `sh -c 'echo $$ > child.pid; exec sleep 30' & while [ ! -s child.pid ]; do sleep 0.01; done; echo finished; exit `+strconv.Itoa(status))
			cmd.Dir = workspace
			cmd.Stdout = &output
			cmd.Stderr = &output
			start := time.Now()
			err := taskprocess.Run(context.Background(), cmd)
			if status == 0 && err != nil {
				t.Fatalf("a passing run was reported as %v", err)
			}
			if status != 0 {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != status {
					t.Fatalf("want exit status %d, got %v", status, err)
				}
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("run waited %s for the descendant", elapsed)
			}
			if !strings.Contains(output.String(), "finished") {
				t.Fatalf("output lost: %q", output.String())
			}
			data, err := os.ReadFile(filepath.Join(workspace, "child.pid"))
			if err != nil {
				t.Fatal(err)
			}
			child, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			if child < 2 {
				t.Fatalf("child pid %q", data)
			}
			stat, err := os.ReadFile("/proc/" + strconv.Itoa(child) + "/stat")
			if err == nil && !strings.Contains(string(stat), ") Z ") && !strings.Contains(string(stat), ") X ") {
				t.Fatalf("descendant survived the run: %s", stat)
			}
		})
	}
}

// Output written just before the leader exits reaches a slow destination
// completely instead of being cut off when the process ends.
func TestSlowOutputDestinationReceivesTheCompleteOutput(t *testing.T) {
	var output slowWriter
	cmd := exec.Command("sh", "-c", `echo first; sleep 0.05; echo last`)
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := taskprocess.Run(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(output.String(), "first\nlast\n") {
		t.Fatalf("output truncated: ...%q", output.String()[max(0, len(output.String())-80):])
	}
}

type slowWriter struct{ strings.Builder }

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(800 * time.Millisecond)
	return w.Builder.Write(p)
}
