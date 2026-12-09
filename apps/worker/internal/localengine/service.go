// Package localengine owns one repository's local service and private control protocol.
package localengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

var ErrStopped = errors.New("engine intentionally stopped; run dirigent start to restart")
var ErrAlreadyRunning = errors.New("repository engine already owns this control root; use dirigent attach or status")

const ProtocolVersion = 1

const localResponseBytes = 4 << 20

type Options struct {
	RespectStop bool   // Login services must preserve an intentional operator stop.
	ProjectKey  string // API origin and project ID; shared across control roots.
	Root        string // Absolute .dirigent control-root path.
	Repository  string
	Secrets     []string
}

type Snapshot struct {
	Cursor     uint64               `json:"cursor"`
	Repository string               `json:"repository"`
	PID        int                  `json:"pid"`
	StartedAt  time.Time            `json:"started_at"`
	Paused     bool                 `json:"paused"`
	Stopped    bool                 `json:"stopped,omitempty"`
	State      string               `json:"state"`
	Detail     string               `json:"detail,omitempty"`
	Tasks      map[string]TaskState `json:"tasks"`
	Queued     int                  `json:"queued"`
	Owner      string               `json:"owner,omitempty"`
	RunID      string               `json:"run_id,omitempty"`
	Health     Health               `json:"health"`
}

// Status is the scheduling state without the retained task projection.
type Status struct {
	Paused bool
	State  string
	Detail string
	Health Health
}

type Controller interface {
	Control(context.Context, Request) error
}

type Request struct {
	TaskID         string `json:"task_id,omitempty"`
	ResourceKind   string `json:"resource_kind,omitempty"`
	ResourceNumber int64  `json:"resource_number,omitempty"`
	RequestID      string `json:"request_id,omitempty"`
	Version        int    `json:"version"`
	Method         string `json:"method"`
	Cursor         uint64 `json:"cursor,omitempty"`
}

type Response struct {
	Version  int       `json:"version"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Events   []Event   `json:"events,omitempty"`
	More     bool      `json:"more,omitempty"`
	Reset    bool      `json:"reset,omitempty"`
	Error    string    `json:"error,omitempty"`
}

type Engine struct {
	stopContext  context.Context
	requestStop  context.CancelFunc
	previousRuns []uuid.UUID
	projectLock  *os.File
	identity     *workerv1.ExecutionIdentity
	controller   Controller
	mu           sync.Mutex
	root         string
	lock         *os.File
	listener     net.Listener
	snapshot     Snapshot
	done         chan struct{}
	closeOnce    sync.Once
	clients      map[net.Conn]bool
	wg           sync.WaitGroup
	journal      *os.File
	journalSize  int64
	recent       []Event
	projection   *projection
	secrets      atomic.Pointer[[]string]
	changed      chan struct{}
}

// Open obtains the kernel lock before inspecting or replacing runtime state.
// The lock inode is deliberately retained after exit; unlinking it permits split ownership.
func Open(options Options) (_ *Engine, err error) {
	if !filepath.IsAbs(options.Root) {
		return nil, errors.New("control root must be absolute")
	}
	for _, dir := range []string{options.Root, filepath.Join(options.Root, "runtime")} {
		if err := privateDirectory(dir); err != nil {
			return nil, err
		}
	}
	lock, err := privateFile(filepath.Join(options.Root, "runtime/engine.lock"), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, ErrAlreadyRunning
	}
	stopContext, requestStop := context.WithCancel(context.Background())
	e := &Engine{stopContext: stopContext, requestStop: requestStop, root: options.Root, lock: lock, done: make(chan struct{}), clients: map[net.Conn]bool{}, changed: make(chan struct{}), snapshot: Snapshot{Repository: options.Repository, PID: os.Getpid(), StartedAt: time.Now().UTC(), State: "idle"}}
	e.AddSecrets(options.Secrets...)
	defer func() {
		if err != nil {
			e.Close()
		}
	}()
	e.projectLock, e.identity, e.previousRuns, err = acquireProject(options.ProjectKey, options.Root)
	if err != nil {
		return nil, err
	}
	pidPath := filepath.Join(options.Root, "runtime/engine.pid")
	if err := safeFile(pidPath); err != nil {
		return nil, err
	}
	// The kernel locks establish process ownership. A stale numeric PID may now
	// identify unrelated work, so the display receipt never blocks safe recovery.
	if err := privateDirectory(filepath.Join(options.Root, "logs")); err != nil {
		return nil, err
	}
	projection, snapshot, err := openProjection(options.Root)
	if err != nil {
		return nil, err
	}
	e.projection = projection
	e.snapshot = snapshot
	if err := e.restore(); err != nil {
		return nil, err
	}
	if options.RespectStop && e.snapshot.Stopped {
		return nil, ErrStopped
	}
	if !options.RespectStop {
		if err := e.append(Event{Kind: Worker, State: "operator_started"}); err != nil {
			return nil, err
		}
	}
	e.snapshot.Owner = e.identity.Owner
	e.snapshot.RunID = e.identity.RunId.String()
	e.snapshot.Repository = options.Repository
	e.snapshot.PID = os.Getpid()
	e.snapshot.StartedAt = time.Now().UTC()
	e.snapshot.Health = Health{Coordinator: "connecting", Webhook: "unknown", Version: buildinfo.Version, Update: "unknown"}
	if err := e.append(Event{Kind: Worker, State: "started"}); err != nil {
		return nil, err
	}
	socket := SocketPath(options.Root)
	if info, statErr := os.Lstat(socket); statErr == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("control socket path is not a socket; preserve it and repair runtime state")
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(statErr) {
		return nil, statErr
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("open local socket (use a shorter repository path if it exceeds the Unix socket path limit): %w", err)
	}
	e.listener = listener
	if err := os.Chmod(socket, 0600); err != nil {
		return nil, err
	}
	pidFile, err := privateFile(pidPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprint(pidFile, os.Getpid())
	closeErr := pidFile.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	e.wg.Add(1)
	go e.accept()
	return e, nil
}

func privateDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("runtime directories must be real directories, not symbolic links")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("runtime directory must belong to the current user")
	}
	return os.Chmod(path, 0700)
}
func safeFile(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 {
		return errors.New("runtime file must be a regular, singly linked file owned by the current user")
	}
	return nil
}
func privateFile(path string, flags int) (*os.File, error) {
	if err := safeFile(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW, 0600)
	if err == nil {
		err = f.Chmod(0600)
		if err != nil {
			f.Close()
		}
	}
	return f, err
}
func SocketPath(root string) string     { return filepath.Join(root, "runtime/control.sock") }
func (e *Engine) Done() <-chan struct{} { return e.done }
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneSnapshot(e.snapshot)
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return Status{Paused: e.snapshot.Paused, State: e.snapshot.State, Detail: e.snapshot.Detail, Health: e.snapshot.Health}
}

func (e *Engine) Close() error {
	var result error
	e.closeOnce.Do(func() {
		e.requestStop()
		e.mu.Lock()
		if e.projection != nil && e.journal != nil {
			result = e.append(Event{Kind: Shutdown, State: "stopped"})
		}
		close(e.done)
		e.mu.Unlock()
		if e.listener != nil {
			e.listener.Close()
		}
		e.mu.Lock()
		for c, control := range e.clients {
			if !control {
				c.Close()
			}
		}
		e.mu.Unlock()
		e.wg.Wait()
		// Only remove a PID record written by this successfully listening engine.
		if e.listener != nil {
			os.Remove(filepath.Join(e.root, "runtime/engine.pid"))
		}
		if e.journal != nil {
			result = errors.Join(result, e.journal.Close())
		}
		if e.projection != nil {
			result = errors.Join(result, e.projection.db.Close())
		}
		if e.projectLock != nil {
			result = errors.Join(result, e.projectLock.Close())
		}
		if e.lock != nil {
			result = errors.Join(result, e.lock.Close())
		}
	})
	return result
}
func (e *Engine) accept() {
	defer e.wg.Done()
	for {
		conn, err := e.listener.Accept()
		if err != nil {
			return
		}
		e.mu.Lock()
		select {
		case <-e.done:
			e.mu.Unlock()
			conn.Close()
			return
		default:
		}
		e.clients[conn] = false
		e.wg.Add(1)
		e.mu.Unlock()
		go func() {
			defer e.wg.Done()
			defer conn.Close()
			defer func() { e.mu.Lock(); delete(e.clients, conn); e.mu.Unlock() }()
			e.serve(conn)
		}()
	}
}
func (e *Engine) serve(conn net.Conn) {
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	var request Request
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&request); err != nil {
		return
	}
	response := Response{Version: ProtocolVersion}
	if request.Version != ProtocolVersion {
		response.Error = "local protocol mismatch: update the Dirigent client and restart the engine with the same version"
	} else {
		switch request.Method {
		case "health":
			snapshot := e.Snapshot()
			response.Snapshot = &snapshot
		case "replay":
			e.mu.Lock()
			var err error
			response, err = e.replay(request.Cursor)
			e.mu.Unlock()
			if err != nil {
				response.Error = "cannot replay activity history"
			}
		case "subscribe":
			e.stream(conn, request.Cursor)
			return
		case "pause", "resume", "stop", "cancel", "reconcile":
			// Preserve accepted controls until their bounded response is written.
			e.mu.Lock()
			e.clients[conn] = true
			e.mu.Unlock()
			if err := e.Control(context.Background(), request); err != nil {
				response.Error = err.Error()
			}

		default:
			response.Error = "unknown local method; use health, replay, subscribe, pause, resume, stop, cancel, reconcile"
		}
	}
	json.NewEncoder(conn).Encode(response)
}
func Call(ctx context.Context, root string, request Request) (Response, error) {
	var response Response
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", SocketPath(root))
	if err != nil {
		return response, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	conn.SetDeadline(deadline)
	if err = json.NewEncoder(conn).Encode(request); err != nil {
		return response, err
	}
	err = json.NewDecoder(io.LimitReader(conn, localResponseBytes)).Decode(&response)
	if err == nil && response.Version != ProtocolVersion {
		err = errors.New("local protocol mismatch: update client and restart engine")
	}
	if err == nil && response.Error != "" {
		err = errors.New(response.Error)
	}
	return response, err
}

// SetController installs the engine-owned scheduler before startup is reported.
func (e *Engine) SetController(controller Controller) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.controller = controller
}

func (e *Engine) Control(ctx context.Context, request Request) error {
	e.mu.Lock()
	controller := e.controller
	e.mu.Unlock()
	if controller != nil {
		return controller.Control(ctx, request)
	}
	switch request.Method {
	case "pause":
		return e.Emit(Event{Kind: Worker, State: "paused"})
	case "resume":
		return e.Emit(Event{Kind: Worker, State: "resumed"})
	case "stop":
		if err := e.Emit(Event{Kind: Worker, State: "operator_stopped"}); err != nil {
			return err
		}
		e.requestStop()
		return nil
	default:
		return errors.New("scheduler is unavailable for this control")
	}
}
