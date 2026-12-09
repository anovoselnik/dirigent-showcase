package taskprocess

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProcessExitDuringProcReadIsDisappearance(t *testing.T) {
	command := exec.Command("sleep", "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { command.Process.Kill(); command.Wait() }()
	file, err := os.Open(fmt.Sprintf("/proc/%d/stat", command.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	environment, err := os.Open(fmt.Sprintf("/proc/%d/environ", command.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer environment.Close()
	command.Process.Kill()
	command.Wait()
	// os.ReadFile has this same open/read race with unrelated process exits
	// during discovery. It must not abort cleanup before signaling owned groups.
	_, err = file.Read(make([]byte, 1024))
	if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("missing procfs exit race: %v", err)
	}
	if !processVanished(err) {
		t.Fatalf("exited process blocked ownership recovery: %v", err)
	}
	// An already-open environ descriptor usually reads empty after exit, but a
	// loaded host can still serve the exited address space. Ownership checks
	// never trust either outcome alone; they recheck liveness below.
	if count, err := environment.Read(make([]byte, 1024)); err != nil && err != io.EOF || count == 0 && err != io.EOF {
		t.Fatalf("unexpected exited environment: %d %v", count, err)
	}
	if _, _, err := processGroupState(command.Process.Pid); !processVanished(err) {
		t.Fatalf("empty environment still has a live group: %v", err)
	}
	if _, err := processIdentity(command.Process.Pid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reaped identity was not absent: %v", err)
	}
}

func TestOwnershipScanDuringExec(t *testing.T) {
	token := processToken()
	script := filepath.Join(t.TempDir(), "exec-loop")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec \"$0\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(script)
	command.Env = append(os.Environ(), ownershipEnvironment+"="+token)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { syscall.Kill(-command.Process.Pid, syscall.SIGKILL); command.Wait() }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		owned, err := ownedGroup(command.Process.Pid, token)
		if err != nil || !owned {
			t.Fatalf("owned process exec lost ownership: owned=%v err=%v", owned, err)
		}
	}
}

func TestDiscoveryStopsDetachedExecProcess(t *testing.T) {
	script := filepath.Join(t.TempDir(), "exec-loop")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec \"$0\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		token := processToken()
		command := exec.Command(script)
		command.Env = append(os.Environ(), ownershipEnvironment+"="+token)
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		identity, err := processIdentity(command.Process.Pid)
		if err != nil {
			command.Process.Kill()
			command.Wait()
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
		err = stopOwnedGroups(0, token, identity)
		alive, checkErr := groupExecuting(command.Process.Pid)
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		command.Wait()
		if err != nil || checkErr != nil || alive {
			t.Fatalf("detached exec process survived discovery: alive=%v stop=%v check=%v", alive, err, checkErr)
		}
	}
}

func TestProcessEnvironmentKeepsTokenBeyondInitialBuffer(t *testing.T) {
	command := exec.Command("sleep", "30")
	command.Env = []string{
		"FIRST=" + strings.Repeat("a", 100<<10),
		"SECOND=" + strings.Repeat("b", 100<<10),
		ownershipEnvironment + "=" + processToken(),
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { command.Process.Kill(); command.Wait() }()
	waitExecuted(t, command)
	identity, err := processIdentity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := discoveryEnvironment(command.Process.Pid, identity)
	expected := strings.Join(command.Env, "\x00") + "\x00"
	if err != nil || string(environment) != expected {
		t.Fatalf("ownership snapshot was truncated: got %d bytes, expected %d: %v", len(environment), len(expected), err)
	}
}

// Start can return while the child still runs the parent's image: its procfs
// exe, cmdline and environ are the test binary's until exec replaces them.
// Production discovery tolerates that pre-exec environment because owned forks
// inherit the token (see discoveryEnvironment). Tests that assert a child's own
// environment wait for its exec to take effect.
func waitExecuted(t *testing.T, command *exec.Cmd) {
	t.Helper()
	binary, err := os.Stat(command.Path)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := os.Stat(fmt.Sprintf("/proc/%d/exe", command.Process.Pid))
		if err == nil && os.SameFile(current, binary) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("child %d did not exec %s: %v", command.Process.Pid, command.Path, err)
		}
		time.Sleep(time.Millisecond)
	}
}
