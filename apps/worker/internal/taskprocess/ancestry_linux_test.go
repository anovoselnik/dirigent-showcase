package taskprocess

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestDescendsFromTokenFollowsAncestry(t *testing.T) {
	token := processToken()
	parent := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
	parent.Env = append(os.Environ(), ownershipEnvironment+"="+token)
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { syscall.Kill(-parent.Process.Pid, syscall.SIGKILL); parent.Wait() }()

	var child int
	deadline := time.Now().Add(2 * time.Second)
	for child == 0 && time.Now().Before(deadline) {
		out, _ := exec.Command("pgrep", "-P", itoa(parent.Process.Pid)).Output()
		for _, field := range splitLines(string(out)) {
			if pid, err := atoi(field); err == nil {
				child = pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if child == 0 {
		t.Fatal("no child process appeared")
	}
	descends, err := descendsFromToken(child, token)
	if err != nil || !descends {
		t.Fatalf("grandchild of a token-bearing process must descend from it: %v %v", descends, err)
	}
	descends, err = descendsFromToken(os.Getpid(), token)
	if err != nil || descends {
		t.Fatalf("the test process must not descend from the token: %v %v", descends, err)
	}
	// A direct child of this process stays ambiguous even without the token.
	plain := exec.Command("sleep", "30")
	if err := plain.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { plain.Process.Kill(); plain.Wait() }()
	descends, err = descendsFromToken(plain.Process.Pid, "other-token")
	if err != nil || !descends {
		t.Fatalf("a child of this process must count as a possible descendant: %v %v", descends, err)
	}
}
