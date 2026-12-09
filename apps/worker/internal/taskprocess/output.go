package taskprocess

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// outputDrainIdle and outputDrainLimit bound how long the output of a stopped
// task is drained. Only a process that escaped ownership can still hold the
// pipe by then, so a pipe that stays quiet or busy past them is closed.
const (
	outputDrainIdle  = 500 * time.Millisecond
	outputDrainLimit = 5 * time.Second
)

// outputRelay copies a task's output through pipes owned by Run instead of
// exec.Cmd. Wait then reports the leader's own exit status as soon as it
// exits, even while a descendant still holds the pipe, and the output is
// drained only after every owned process was stopped.
type outputRelay struct {
	readers  []*os.File
	writers  []*os.File
	copies   sync.WaitGroup
	errs     []error
	lock     sync.Mutex
	progress atomic.Int64
	writing  atomic.Int32
}

func relayOutput(cmd *exec.Cmd) (*outputRelay, error) {
	relay := &outputRelay{}
	relay.progress.Store(time.Now().UnixNano())
	stdout, err := relay.pipe(cmd.Stdout)
	if err != nil {
		relay.abort()
		return nil, err
	}
	stderr := stdout
	if !sameWriter(cmd.Stdout, cmd.Stderr) {
		if stderr, err = relay.pipe(cmd.Stderr); err != nil {
			relay.abort()
			return nil, err
		}
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	return relay, nil
}

// pipe returns the write end the task inherits for destination, or nil when
// exec.Cmd hands destination to the task directly.
func (r *outputRelay) pipe(destination io.Writer) (*os.File, error) {
	if destination == nil {
		return nil, nil
	}
	if _, direct := destination.(*os.File); direct {
		return nil, nil
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	r.readers = append(r.readers, reader)
	r.writers = append(r.writers, writer)
	r.copies.Add(1)
	go func() {
		defer r.copies.Done()
		err := r.copy(destination, reader)
		// A failed destination must not leave the task blocked on a full pipe.
		_ = reader.Close()
		if err != nil && !errors.Is(err, os.ErrClosed) {
			r.lock.Lock()
			r.errs = append(r.errs, err)
			r.lock.Unlock()
		}
	}()
	return writer, nil
}

func (r *outputRelay) copy(destination io.Writer, source io.Reader) error {
	buffer := make([]byte, 32<<10)
	for {
		n, err := source.Read(buffer)
		if n > 0 {
			// A slow destination is not an idle pipe.
			r.writing.Add(1)
			_, writeErr := destination.Write(buffer[:n])
			r.progress.Store(time.Now().UnixNano())
			r.writing.Add(-1)
			if writeErr != nil {
				return writeErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// started closes the controller's copies of the write ends once the task
// holds its own, so the pipe ends when the last task process releases it.
func (r *outputRelay) started() {
	for _, writer := range r.writers {
		_ = writer.Close()
	}
	r.writers = nil
}

func (r *outputRelay) abort() {
	r.started()
	for _, reader := range r.readers {
		_ = reader.Close()
	}
	r.copies.Wait()
}

// finish drains the remaining output. It runs after the task's processes
// were stopped; output still arriving keeps the drain going up to its limit.
func (r *outputRelay) finish() error {
	r.started()
	done := make(chan struct{})
	go func() {
		r.copies.Wait()
		close(done)
	}()
	limit := time.NewTimer(outputDrainLimit)
	defer limit.Stop()
	ticker := time.NewTicker(outputDrainIdle / 5)
	defer ticker.Stop()
	r.progress.Store(time.Now().UnixNano())
	for drained := false; !drained; {
		select {
		case <-done:
			drained = true
		case <-limit.C:
			r.abort()
			drained = true
		case <-ticker.C:
			if r.writing.Load() == 0 && time.Since(time.Unix(0, r.progress.Load())) >= outputDrainIdle {
				r.abort()
				drained = true
			}
		}
	}
	<-done
	r.lock.Lock()
	defer r.lock.Unlock()
	return errors.Join(r.errs...)
}

// sameWriter mirrors exec.Cmd: one pipe serves stdout and stderr when both
// name the same writer, keeping their output in order.
func sameWriter(a, b io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

// exitResult reports the leader's own exit status when Wait gave up on I/O
// that a stopped descendant could no longer complete.
func exitResult(cmd *exec.Cmd, err error) error {
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}
