package taskprocess

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const launchCommand = "__dirigent_owned_process"

// A child cannot execute task code before its process identity is durable. If
// the controller crashes during launch, the inherited pipe closes and this
// wrapper exits without touching the workspace.
func init() {
	if len(os.Args) < 5 || os.Args[1] != launchCommand {
		return
	}
	fd, err := strconv.Atoi(os.Args[2])
	if err != nil || fd < 3 {
		os.Exit(125)
	}
	gate := os.NewFile(uintptr(fd), "execution-gate")
	var ready [1]byte
	_, err = io.ReadFull(gate, ready[:])
	gate.Close()
	if err != nil || ready[0] != 1 {
		os.Exit(125)
	}
	if syscall.Exec(os.Args[3], os.Args[4:], os.Environ()) != nil {
		os.Exit(126)
	}
}

func gateLaunch(cmd *exec.Cmd) (reader, writer *os.File, err error) {
	binary, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	reader, writer, err = os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	fd := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, reader)
	cmd.Args = append([]string{binary, launchCommand, strconv.Itoa(fd), cmd.Path}, cmd.Args...)
	cmd.Path = binary
	return reader, writer, nil
}
