package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func terminalFiles(input io.Reader, output io.Writer) (*os.File, *os.File, bool) {
	in, inOK := input.(*os.File)
	out, outOK := output.(*os.File)
	return in, out, inOK && outOK && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd())) && os.Getenv("TERM") != "dumb"
}

func attachTerminal(ctx context.Context, control string, input, output *os.File, cursor uint64) error {
	state, err := term.MakeRaw(int(input.Fd()))
	if err != nil {
		return err
	}
	defer term.Restore(int(input.Fd()), state)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	keys := make(chan byte, 16)
	sizes := make(chan commandcenter.Size, 1)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGWINCH)
	defer signal.Stop(signals)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(keys)
		// Poll keeps an idle input read cancellable without closing the caller's stdin.
		fds := []unix.PollFd{{Fd: int32(input.Fd()), Events: unix.POLLIN}}
		for ctx.Err() == nil {
			select {
			case <-signals:
				width, height, err := term.GetSize(int(output.Fd()))
				if err == nil {
					select {
					case sizes <- commandcenter.Size{Width: width, Height: height}:
					default:
					}
				}
			default:
			}
			// Input readiness wakes immediately; the timeout only bounds idle
			// cancellation and resize handling without 50 wakeups per second.
			n, err := unix.Poll(fds, 100)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return
			}
			if n == 0 {
				continue
			}
			if fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return
			}
			var buffer [32]byte
			count, err := input.Read(buffer[:])
			if err != nil {
				return
			}
			for _, key := range buffer[:count] {
				select {
				case keys <- key:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	width, height, err := term.GetSize(int(output.Fd()))
	if err != nil {
		return err
	}
	return commandcenter.Run(ctx, control, output, commandcenter.Options{Keys: keys, Sizes: sizes, Width: width, Height: height, Cursor: cursor, Terminal: true})
}
