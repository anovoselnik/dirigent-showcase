package devenv_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"golang.org/x/sys/unix"
)

const terminalProbeHelper = "DIRIGENT_DEVENV_TERMINAL_PROBE"

// A command run from a terminal, such as dirigent setup, owns the terminal's
// foreground process group. The interactive shell of the probe must not be
// stopped for trying to take that terminal over.
func TestEnvironmentProbeCompletesUnderAControllingTerminal(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("bash unavailable")
	}
	_, workspace := developerMachine(t)
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("pseudo-terminals unavailable")
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	go io.Copy(io.Discard, master)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The helper leads a session whose controlling terminal is the pty, as a
	// command started from a terminal does.
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEnvironmentProbeTerminalHelper$")
	cmd.Env = append(os.Environ(), terminalProbeHelper+"="+workspace)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Run(); err != nil {
		t.Fatalf("probe under a controlling terminal: %v", err)
	}
}

func TestEnvironmentProbeTerminalHelper(t *testing.T) {
	workspace := os.Getenv(terminalProbeHelper)
	if workspace == "" {
		t.Skip("helper for TestEnvironmentProbeCompletesUnderAControllingTerminal")
	}
	// Shorter than the probe timeout, so a stopped shell fails fast.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	environment, err := devenv.Environment(ctx, workspace, devenv.Task{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(environment, "DEVELOPER_SECRET_STORE=from-rc") {
		t.Fatal("interactive startup files did not run")
	}
}
