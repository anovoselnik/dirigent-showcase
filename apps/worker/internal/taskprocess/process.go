// Package taskprocess owns the process group of one engine task, never the TUI.
package taskprocess

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func Run(ctx context.Context, cmd *exec.Cmd) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	attributes := syscall.SysProcAttr{}
	if cmd.SysProcAttr != nil {
		attributes = *cmd.SysProcAttr
	}
	// A session leader already leads its own process group, and Go refuses to
	// start a process that asks for both.
	if !attributes.Setsid {
		attributes.Setpgid = true
	}
	cmd.SysProcAttr = &attributes
	cmd.WaitDelay = 500 * time.Millisecond
	token := processToken()
	record, err := prepareRecord(ctx, token)
	if err != nil {
		return err
	}
	if record != "" {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		environment := make([]string, 0, len(cmd.Env)+1)
		for _, value := range cmd.Env {
			if !strings.HasPrefix(value, ownershipEnvironment+"=") {
				environment = append(environment, value)
			}
		}
		cmd.Env = append(environment, ownershipEnvironment+"="+token)
	}
	var gate *os.File
	if record != "" {
		reader, writer, err := gateLaunch(cmd)
		if err != nil {
			return err
		}
		defer reader.Close()
		defer writer.Close()
		gate = writer
	}
	// Registered before the stop below, so output drains after it.
	output, err := relayOutput(cmd)
	if err != nil {
		if record != "" {
			_ = os.Remove(record)
		}
		return err
	}
	defer func() { result = errors.Join(result, output.finish()) }()
	err = cmd.Start()
	output.started()
	if err != nil {
		if record != "" {
			_ = os.Remove(record)
		}
		return err
	}
	identity, startErr := recordStarted(record, cmd.Process.Pid, token)
	defer func() {
		stopped := waitStopped(cmd.Process.Pid)
		// A failed identity read leaves the gate closed: only the wrapper ran.
		if record != "" && identity != "" {
			stopped = stopOwnedGroups(cmd.Process.Pid, token, identity)
		}
		result = errors.Join(result, stopped)
		if stopped == nil && record != "" {
			result = errors.Join(result, os.Remove(record))
		}
	}()
	if startErr != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return startErr
	}
	if gate != nil {
		if _, err := gate.Write([]byte{1}); err != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
			return err
		}
		_ = gate.Close()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		// A task cannot leave background children running after its leader
		// exits, nor hold its output open; the deferred stop reaches those
		// that left the group.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return exitResult(cmd, err)
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		timer := time.NewTimer(500 * time.Millisecond)
		defer timer.Stop()
		// Keep the grace deadline even if the leader exits before its children.
		var result error
		exited := false
		select {
		case result = <-done:
			exited = true
			<-timer.C
		case <-timer.C:
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if !exited {
			result = <-done
		}
		return errors.Join(ctx.Err(), exitResult(cmd, result))
	}
}
