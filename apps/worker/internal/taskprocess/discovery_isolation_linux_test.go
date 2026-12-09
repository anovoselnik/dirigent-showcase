//go:build process_isolation

package taskprocess

// This fixture intentionally makes a same-user process unreadable. Run it
// separately so it cannot block another package's ownership checks.
import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestUnreadableProcessHelper(t *testing.T) {
	ready := os.Getenv("UNREADABLE_PROCESS_HELPER")
	if ready == "" {
		t.Skip("subprocess fixture")
	}
	// PR_SET_DUMPABLE makes this process's environment unreadable to peers.
	if _, _, err := syscall.RawSyscall6(syscall.SYS_PRCTL, 4, 0, 0, 0, 0, 0); err != 0 {
		t.Fatal(err)
	}
	if err := os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		time.Sleep(time.Second)
	}
}

func TestDiscoveryExcludesOlderUnreadableProcessesAndBlocksNewerOnes(t *testing.T) {
	earlier, err := processIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	command := exec.Command(os.Args[0], "-test.run=^TestUnreadableProcessHelper$")
	command.Env = append(os.Environ(), "UNREADABLE_PROCESS_HELPER="+ready)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { command.Process.Kill(); command.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unreadable process did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", command.Process.Pid)); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("fixture environment was not protected: %v", err)
	}
	if err := stopOwnedGroups(0, processToken(), earlier); err == nil {
		t.Fatal("unresolved possible descendant was treated as absent")
	}
	if err := command.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("unproven process was signaled", err)
	}
	// Ensure the lower bound is later even on kernels with coarse start ticks.
	time.Sleep(50 * time.Millisecond)
	later := exec.Command("sleep", "30")
	if err := later.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { later.Process.Kill(); later.Wait() }()
	identity, err := processIdentity(later.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := stopOwnedGroups(0, processToken(), identity); err != nil {
		t.Fatalf("older unrelated process blocked cleanup: %v", err)
	}
}

// Bash briefly exposes this exact NAME\0VALUE layout while importing its
// environment. Persisting it here proves discovery never mistakes it for absence.
func TestDiscoveryBlocksSplitOwnershipVariable(t *testing.T) {
	token := processToken()
	command := exec.Command("sleep", "30")
	command.Env = []string{ownershipEnvironment, token}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { command.Process.Kill(); command.Wait() }()
	identity, err := processIdentity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		environment, err := processEnvironment(command.Process.Pid)
		if err == nil && string(environment) == ownershipEnvironment+"\x00"+token+"\x00" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("split environment fixture was not preserved: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := stopOwnedGroups(0, token, identity); err == nil {
		t.Fatal("split ownership variable was treated as absent")
	}
	if err := command.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("unproven process was signaled", err)
	}
}
