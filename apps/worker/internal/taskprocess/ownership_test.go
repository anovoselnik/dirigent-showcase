package taskprocess

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOwnedProcessCrashHelper(t *testing.T) {
	if os.Getenv("OWNED_PROCESS_HELPER") == "" {
		t.Skip("subprocess fixture")
	}
	directory := os.Getenv("OWNED_PROCESS_HELPER")
	command := exec.Command("sh", "-c", `echo $$ > "$1"; sh -c 'trap "" TERM; while :; do sleep 1; done' & wait`, "sh", filepath.Join(directory, "leader"))
	if err := Run(WithRegistry(context.Background(), filepath.Join(directory, "records")), command); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryStopsSurvivingGroupAfterControllerCrash(t *testing.T) {
	directory := t.TempDir()
	helper := exec.Command(os.Args[0], "-test.run=^TestOwnedProcessCrashHelper$")
	helper.Env = append(os.Environ(), "OWNED_PROCESS_HELPER="+directory)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { helper.Process.Kill(); helper.Wait() }()
	var pid int
	defer func() {
		if pid > 1 {
			if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
				t.Errorf("clean up fixture process group: %v", err)
			}
		}
	}()
	recorded := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(filepath.Join(directory, "leader"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		records, _ := os.ReadDir(filepath.Join(directory, "records"))
		if pid > 0 && len(records) == 1 {
			data, _ := os.ReadFile(filepath.Join(directory, "records", records[0].Name()))
			var record processRecord
			if json.Unmarshal(data, &record) == nil && record.PID == pid && record.Identity != "" && record.Token != "" {
				recorded = true
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	if !recorded {
		t.Fatal("owned child did not finish recording its launch")
	}
	helper.Process.Kill()
	helper.Wait()
	if alive, err := groupExecuting(pid); err != nil || !alive {
		t.Fatalf("fixture child must survive its controller: %v %v", alive, err)
	}
	if err := Recover(filepath.Join(directory, "records")); err != nil {
		t.Fatal(err)
	}
	if alive, err := groupExecuting(pid); err != nil || alive {
		t.Fatalf("execution survived recovery: %v %v", alive, err)
	}
	if err := Recover(filepath.Join(directory, "records")); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryRefusesUnrelatedGroupAndReusedIdentity(t *testing.T) {
	command := exec.Command("sleep", "30")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { command.Process.Kill(); command.Wait() }()
	identity, err := processIdentity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	record := processRecord{PID: command.Process.Pid, Identity: identity, Token: "different-owner"}
	for _, changedIdentity := range []bool{false, true} {
		if changedIdentity {
			record.Identity = "previous-boot:" + identity
		}
		data, _ := json.Marshal(record)
		os.WriteFile(filepath.Join(directory, "process-stale"), data, 0600)
		if err := Recover(directory); err == nil {
			t.Fatal("ambiguous ownership was accepted")
		}
		if err := command.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatal("unrelated process was signaled", err)
		}
	}
}

func TestInterruptedLaunchRemainsBlocked(t *testing.T) {
	directory := t.TempDir()
	os.WriteFile(filepath.Join(directory, "process-incomplete"), nil, 0600)
	if err := Recover(directory); err == nil {
		t.Fatal("unconfirmed process launch was released")
	}
}

func TestGatedLaunchCrashHelper(t *testing.T) {
	directory := os.Getenv("GATED_LAUNCH_HELPER")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	token := processToken()
	if _, err := prepareRecord(WithRegistry(context.Background(), filepath.Join(directory, "records")), token); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("sh", "-c", `echo unsafe > "$1"`, "sh", filepath.Join(directory, "executed"))
	command.Env = append(os.Environ(), ownershipEnvironment+"="+token)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	reader, writer, err := gateLaunch(command)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(directory, "gated-pid"), []byte(strconv.Itoa(command.Process.Pid)), 0600)
	select {}
}

func TestCrashBeforeProcessIdentityIsRecordedCannotExecuteTask(t *testing.T) {
	directory := t.TempDir()
	helper := exec.Command(os.Args[0], "-test.run=^TestGatedLaunchCrashHelper$")
	helper.Env = append(os.Environ(), "GATED_LAUNCH_HELPER="+directory)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { helper.Process.Kill(); helper.Wait() }()
	var pid int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(filepath.Join(directory, "gated-pid"))
		pid, _ = strconv.Atoi(string(data))
		if pid > 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if pid < 2 {
		t.Fatal("child did not reach launch gate")
	}
	helper.Process.Kill()
	helper.Wait()
	for range 2 {
		if err := Recover(filepath.Join(directory, "records")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(directory, "executed")); !os.IsNotExist(err) {
		t.Fatal("task executed before durable process identity")
	}
	if err := waitStopped(pid); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyTokenLaunchRecordIsAutomaticallyDiscarded(t *testing.T) {
	directory := t.TempDir()
	os.WriteFile(filepath.Join(directory, "process-"+processToken()), nil, 0600)
	if err := Recover(directory); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(directory)
	if len(entries) != 0 {
		t.Fatal("stale gated launch required manual cleanup")
	}
}

func TestEscapedTaskDescendantHelper(t *testing.T) {
	directory := os.Getenv("ESCAPED_TASK_HELPER")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	command := exec.Command("sleep", "30")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "escaped-pid"), []byte(strconv.Itoa(command.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	command.Wait()
}

func TestEscapedTaskControllerHelper(t *testing.T) {
	directory := os.Getenv("ESCAPED_TASK_CONTROLLER")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	command := exec.Command(os.Args[0], "-test.run=^TestEscapedTaskDescendantHelper$")
	command.Env = append(os.Environ(), "ESCAPED_TASK_HELPER="+directory)
	if err := Run(WithRegistry(context.Background(), filepath.Join(directory, "records")), command); err != nil {
		t.Fatal(err)
	}
}

func TestTaskCleanupStopsDescendantsInNewSessions(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(strconv.FormatBool(crash), func(t *testing.T) {
			directory := t.TempDir()
			ctx, cancel := context.WithCancel(WithRegistry(context.Background(), filepath.Join(directory, "records")))
			defer cancel()
			done := make(chan error, 1)
			var controller *exec.Cmd
			if crash {
				controller = exec.Command(os.Args[0], "-test.run=^TestEscapedTaskControllerHelper$")
				controller.Env = append(os.Environ(), "ESCAPED_TASK_CONTROLLER="+directory)
				if err := controller.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() { controller.Process.Kill(); controller.Wait() }()
			} else {
				command := exec.Command(os.Args[0], "-test.run=^TestEscapedTaskDescendantHelper$")
				command.Env = append(os.Environ(), "ESCAPED_TASK_HELPER="+directory)
				go func() { done <- Run(ctx, command) }()
			}
			var pid int
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				data, _ := os.ReadFile(filepath.Join(directory, "escaped-pid"))
				pid, _ = strconv.Atoi(string(data))
				if pid > 1 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if pid < 2 {
				t.Fatal("descendant did not enter a new session")
			}
			defer syscall.Kill(-pid, syscall.SIGKILL)
			if crash {
				// Kill the controller before recovery, so its normal Run cleanup
				// cannot race recovery to remove the same ownership record.
				if err := controller.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				controller.Wait()
				if err := Recover(filepath.Join(directory, "records")); err != nil {
					t.Fatal(err)
				}
				done <- nil
			} else {
				cancel()
			}
			var executionErr error
			select {
			case executionErr = <-done:
			case <-time.After(7 * time.Second):
				t.Fatal("task cleanup exceeded shutdown bound")
			}
			if alive, err := groupExecuting(pid); err != nil || alive {
				t.Fatalf("detached descendant survived: %v %v; execution: %v", alive, err, executionErr)
			}
		})
	}
}

func TestTaskCleanupDoesNotStopAnotherActiveTask(t *testing.T) {
	registry := t.TempDir()
	ctx, cancel := context.WithCancel(TaskContext(WithRegistry(context.Background(), registry)))
	defer cancel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	command := exec.Command("sh", "-c", `echo $$ > "$1"; exec sleep 30`, "sh", pidFile)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, command) }()
	var pid int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if pid > 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if pid < 2 {
		t.Fatal("other task did not start")
	}
	other := TaskContext(WithRegistry(context.Background(), registry))
	if err := Run(other, exec.Command("true")); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmStopped(other); err != nil {
		t.Fatal(err)
	}
	if alive, err := groupExecuting(pid); err != nil || !alive {
		t.Fatalf("issue cleanup stopped another task: %v %v", alive, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(7 * time.Second):
		t.Fatal("active task failed to stop")
	}
	if err := Recover(registry); err != nil {
		t.Fatal(err)
	}
}
