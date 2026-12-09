package main

import (
	"context"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func TestTerminalRestoresInputAndLeavesActiveEngineOnDetach(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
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
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 35, Col: 120}); err != nil {
		t.Fatal(err)
	}
	before, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/terminal"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: "active-lease", State: "running"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- attachTerminal(ctx, root, slave, slave, 0) }()
	painted := make(chan struct{})
	go func() {
		var output strings.Builder
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			if err != nil {
				return
			}
			output.Write(buffer[:n])
			if strings.Contains(output.String(), "active-lease") {
				close(painted)
				io.Copy(io.Discard, master)
				return
			}
		}
	}()
	select {
	case <-painted:
	case <-ctx.Done():
		t.Fatal("terminal never painted")
	}
	if _, err := master.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	after, err := term.GetState(int(slave.Fd()))
	if err != nil || *before != *after {
		t.Fatalf("terminal state not restored: %v", err)
	}
	if engine.Snapshot().Tasks["active-lease"].State != "running" {
		t.Fatal("detach changed active task")
	}
}
