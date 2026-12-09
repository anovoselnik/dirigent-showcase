// Package workspace owns execution workspaces under a resolved control root.
// Each is an ordinary linked worktree of the developer's checkout, so a
// project's own worktree scripts work there as in a worktree made by hand.
// A Lease must remain held until all commands and agent processes have stopped.
package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"golang.org/x/sys/unix"
)

var (
	ErrLocked            = errors.New("resource workspace is already acquired")
	ErrPreserved         = errors.New("execution workspace changed unexpectedly; the attempt stops and a fresh attempt starts from current repository facts")
	ErrUnfinishedScratch = errors.New("unfinished attempt scratch remains; discard it before preparing a fresh workspace")
	ErrDiskPressure      = errors.New("insufficient free disk space for a new workspace")
)

// Resource identifies one issue or pull request within this control root's repository.
type Resource struct {
	Kind   string `json:"kind"`
	Number int64  `json:"number"`
}

func (r Resource) key() (string, error) {
	if (r.Kind != "issue" && r.Kind != "pull_request") || r.Number < 1 {
		return "", errors.New("resource must be an issue or pull_request with a positive number")
	}
	return fmt.Sprintf("%s-%d", r.Kind, r.Number), nil
}

type Request struct {
	Resource Resource
	Origin   string // Credential-free Git remote URL or absolute local repository path.
	Branch   string // Intended publication branch, not the user's checked-out branch.
	Head     string // Full immutable commit ID, never a branch name or abbreviated SHA.
	TaskID   string
	// Output receives the setup command's output.
	Output io.Writer
}

// SetupFailed reports that the project's setup command failed in a fresh
// workspace. It blocks the task; it is not a failed check of the change.
type SetupFailed struct {
	Command, OutputTail string
	Err                 error
}

func (e *SetupFailed) Error() string {
	return fmt.Sprintf("setup command %q failed in the fresh execution workspace: %v", e.Command, e.Err)
}
func (e *SetupFailed) Unwrap() error { return e.Err }

// Handoff names the command, its failure and the end of its output within
// a human handoff's 300 characters.
func (e *SetupFailed) Handoff() string {
	bound := func(value string, limit int) string {
		runes := []rune(strings.Join(strings.Fields(value), " "))
		if len(runes) > limit {
			return string(runes[:limit-1]) + "…"
		}
		return string(runes)
	}
	reason := fmt.Sprintf("Setup command %q failed: %s", bound(e.Command, 60), bound(e.Err.Error(), 80))
	if tail := []rune(strings.Join(strings.Fields(e.OutputTail), " ")); len(tail) > 0 {
		if len(tail) > 120 {
			tail = append([]rune("…"), tail[len(tail)-119:]...)
		}
		reason += ". Output: " + string(tail)
	}
	return reason
}

// setupOutputLimit bounds the setup output kept for the task's handoff.
const setupOutputLimit = 4 << 10

// State records one disposable attempt workspace so interrupted scratch can be
// found and removed before a fresh attempt.
type State struct {
	Resource Resource  `json:"resource"`
	Path     string    `json:"path"`
	Branch   string    `json:"branch"`
	Head     string    `json:"head"`
	Baseline string    `json:"baseline"`
	LastUsed time.Time `json:"last_used"`
}
type Activity struct {
	Resource Resource
	TaskID   string
	State    string
	Path     string
	Head     string
}
type Options struct {
	Root string
	// Source is the developer's checkout; workspaces are its linked worktrees.
	// It defaults to the directory containing Root.
	Source string
	// Setup is the project's setup command, run once in each fresh workspace.
	Setup string
	Now   func() time.Time
	// MinimumFreeBytes defaults to 1 GiB. Pressure never triggers automatic deletion.
	MinimumFreeBytes uint64
	FreeBytes        func(string) (uint64, error)
	Activity         func(Activity)
	// FetchTimeout limits each fetch from origin; it defaults to
	// DefaultFetchTimeout.
	FetchTimeout time.Duration
}
type Manager struct {
	// repository is the Git directory shared by the developer's checkout and
	// its worktrees; it stores the objects every workspace uses.
	root, base, source, repository string
	options                        Options
}
type Lease struct {
	update  *UpdatePlan
	manager *Manager
	key     string
	state   State
	taskID  string
	lock    *os.File
	mu      sync.Mutex
	// resumed is the applied partial progress that replaces the clean head as
	// the provider fallback baseline.
	resumed []byte
	// head is the last commit the controller checked out or created. A
	// controller commit always has this parent, whatever an agent committed.
	head string
}

func New(options Options) (*Manager, error) {
	if !filepath.IsAbs(options.Root) {
		return nil, errors.New("control root must be an absolute resolved path")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.MinimumFreeBytes == 0 {
		options.MinimumFreeBytes = 1 << 30
	}
	if options.FreeBytes == nil {
		options.FreeBytes = freeBytes
	}
	if options.FetchTimeout <= 0 {
		options.FetchTimeout = DefaultFetchTimeout
	}
	root := filepath.Clean(options.Root)
	m := &Manager{root: root, base: filepath.Join(root, "workspaces"), options: options}
	parent, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil || parent != filepath.Dir(root) {
		return nil, errors.New("control root must be resolved without symbolic links")
	}
	m.source = options.Source
	if m.source == "" {
		m.source = parent
	}
	repository, err := git(context.Background(), m.source, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, errors.New("execution workspaces are worktrees of the developer's checkout; run Dirigent from inside the repository")
	}
	if m.repository, err = filepath.EvalSymlinks(repository); err != nil {
		return nil, err
	}
	if err := directory(root); err != nil {
		return nil, err
	}
	if err := protectWorkspaces(root); err != nil {
		return nil, err
	}
	for _, path := range []string{m.base, filepath.Join(m.base, "locks"), filepath.Join(m.base, "records"), filepath.Join(m.base, "trees")} {
		if err := directory(path); err != nil {
			return nil, err
		}
	}
	return m, nil
}
func (m *Manager) Prepare(ctx context.Context, request Request) (_ *Lease, err error) {
	if err := m.checkDirectories(); err != nil {
		return nil, err
	}
	if err := validateOrigin(request.Origin); err != nil {
		return nil, err
	}
	key, err := request.Resource.key()
	if err != nil {
		return nil, err
	}
	if !regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`).MatchString(request.Head) {
		return nil, errors.New("head must be a full immutable commit ID")
	}
	if _, err := git(ctx, m.base, "check-ref-format", "refs/heads/"+request.Branch); err != nil || request.Branch == "" {
		return nil, errors.New("invalid publication branch")
	}
	lock, err := acquire(ctx, filepath.Join(m.base, "locks", key+".lock"), false)
	if err != nil {
		return nil, err
	}
	lease := &Lease{manager: m, key: key, lock: lock, taskID: request.TaskID, head: request.Head}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	shared, err := acquire(ctx, filepath.Join(m.base, "locks", "repository.lock"), true)
	if err != nil {
		return nil, err
	}
	defer shared.Close()
	if _, err := m.load(key); err == nil {
		return nil, ErrUnfinishedScratch
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := m.checkSpace(); err != nil {
		return nil, err
	}
	remote, err := m.remoteEnvironment(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.refresh(ctx, remote, request.Origin); err != nil {
		return nil, err
	}
	if _, err := git(ctx, m.repository, "cat-file", "-e", request.Head+"^{commit}"); err != nil {
		if err := m.fetch(ctx, remote, request.Origin, "--no-tags", "--no-write-fetch-head", request.Origin, request.Head); err != nil {
			return nil, err
		}
	}
	objectType, err := git(ctx, m.repository, "cat-file", "-t", request.Head)
	if err != nil || objectType != "commit" {
		return nil, errors.New("head must identify a commit object")
	}
	// Fetching can consume the reserve checked before the fetch.
	if err := m.checkSpace(); err != nil {
		return nil, err
	}
	path := filepath.Join(m.base, "trees", key)
	lease.state = State{Resource: request.Resource, Path: path, Branch: request.Branch, Head: request.Head, Baseline: request.Head, LastUsed: m.options.Now().UTC()}
	// Record the scratch before Git mutation so an interrupted creation is discarded on the next start.
	if err := m.save(key, lease.state); err != nil {
		return nil, err
	}
	// A detached worktree adds no branch to the developer's checkout.
	if _, err := git(ctx, m.repository, "worktree", "add", "--detach", path, request.Head); err != nil {
		return nil, err
	}
	m.emit(lease, "prepared")
	// Setup can take long; other resources need not wait for it.
	_ = shared.Close()
	if err := m.setup(ctx, lease, request.Output); err != nil {
		return nil, err
	}
	return lease, nil
}

// setup runs the project's setup command once in a fresh workspace. It may
// create ignored files such as dependencies and local configuration, but no
// change a publication would contain.
func (m *Manager) setup(ctx context.Context, lease *Lease, output io.Writer) error {
	command := m.options.Setup
	if command == "" {
		return nil
	}
	tail := devenv.NewTail(setupOutputLimit)
	writer := io.Writer(tail)
	if output != nil {
		writer = io.MultiWriter(output, tail)
	}
	if err := devenv.Run(ctx, lease.Task(), command, writer); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &SetupFailed{Command: command, OutputTail: tail.String(), Err: err}
	}
	head, err := git(ctx, lease.state.Path, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != lease.head {
		return &SetupFailed{Command: command, OutputTail: tail.String(), Err: errors.New("it moved the workspace away from the task's head commit")}
	}
	status, err := git(ctx, lease.state.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		paths := strings.Split(status, "\n")
		if len(paths) > 5 {
			paths = append(paths[:5], "…")
		}
		return &SetupFailed{Command: command, OutputTail: tail.String(), Err: fmt.Errorf("it left changes a publication would contain (%s); ignore generated files in .gitignore", strings.Join(paths, "; "))}
	}
	return nil
}

// Task names this workspace for commands and agent turns run in it.
func (lease *Lease) Task() devenv.Task {
	return devenv.Task{Workspace: lease.state.Path, Source: lease.manager.source, TaskID: lease.taskID}
}

// refresh fetches every origin branch into Dirigent's own namespace of the
// developer's repository. The developer's branches and remote-tracking refs
// are left alone.
func (m *Manager) refresh(ctx context.Context, environment []string, origin string) error {
	if origin == "" || strings.HasPrefix(origin, "-") {
		return errors.New("a repository origin is required")
	}
	return m.fetch(ctx, environment, origin, "--prune", "--no-tags", "--no-write-fetch-head", origin, "+refs/heads/*:"+remoteNamespace+"*")
}

// remoteNamespace holds the origin branches Dirigent fetched.
const remoteNamespace = "refs/dirigent/remotes/origin/"

// Close relinquishes disposable attempt storage without inspecting its abandoned tree.
func (l *Lease) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lock == nil {
		return nil
	}
	err := l.lock.Close()
	l.lock = nil
	return err
}

func (m *Manager) record(key string) string { return filepath.Join(m.base, "records", key+".json") }
func (m *Manager) save(key string, state State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Join(m.base, "records"), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), m.record(key))
}
func (m *Manager) emit(l *Lease, state string) {
	if m.options.Activity != nil {
		m.options.Activity(Activity{Resource: l.state.Resource, TaskID: l.taskID, State: state, Path: l.state.Path, Head: l.state.Head})
	}
}
func git(ctx context.Context, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	if err := gitOutput(ctx, dir, &out, args...); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// gitOutput runs a local Git command. It ignores the caller's Git routing and
// the developer's global and system configuration, disables hooks and never
// prompts. Commands that reach origin use fetch instead.
func gitOutput(ctx context.Context, dir string, output io.Writer, args ...string) error {
	return gitInput(ctx, dir, nil, output, args...)
}

// gitInput is gitOutput with standard input.
func gitInput(ctx context.Context, dir string, input io.Reader, output io.Writer, args ...string) error {
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	cmd.Stdin = input
	cmd.Stdout = output
	err := taskprocess.Run(ctx, cmd)
	if err != nil {
		return fmt.Errorf("workspace git %s failed: %w", args[0], err)
	}
	return nil
}
func directory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("workspace directories must not be symbolic links")
	}
	return nil
}
func acquire(ctx context.Context, path string, wait bool) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if (err != unix.EWOULDBLOCK && err != unix.EAGAIN) || !wait {
			file.Close()
			if err == unix.EWOULDBLOCK || err == unix.EAGAIN {
				return nil, ErrLocked
			}
			return nil, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
func freeBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	err := unix.Statfs(path, &stat)
	return stat.Bavail * uint64(stat.Bsize), err
}

func (m *Manager) load(key string) (State, error) {
	var state State
	info, err := os.Lstat(m.record(key))
	if err != nil {
		return state, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16384 {
		return state, ErrPreserved
	}
	data, err := os.ReadFile(m.record(key))
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, ErrPreserved
	}
	actual, err := state.Resource.key()
	if err != nil || actual != key || state.Path != filepath.Join(m.base, "trees", key) {
		return state, ErrPreserved
	}
	return state, nil
}

func (m *Manager) checkDirectories() error {
	for _, path := range []string{m.root, m.base, filepath.Join(m.base, "locks"), filepath.Join(m.base, "records"), filepath.Join(m.base, "trees"), m.repository} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return ErrPreserved
		}
	}
	return nil
}
func validateOrigin(origin string) error {
	if filepath.IsAbs(origin) {
		return nil
	}
	if strings.Contains(origin, "://") {
		parsed, err := url.Parse(origin)
		if err == nil && (parsed.Scheme == "https" || parsed.Scheme == "ssh" || parsed.Scheme == "file") && parsed.RawQuery == "" && parsed.Fragment == "" {
			if parsed.User == nil || (parsed.Scheme == "ssh" && !strings.Contains(parsed.User.String(), ":")) {
				return nil
			}
		}
	} else if regexp.MustCompile(`^(?:[a-zA-Z0-9._-]+@)?[a-zA-Z0-9.-]+:[a-zA-Z0-9_./-]+$`).MatchString(origin) {
		return nil
	}
	return errors.New("origin must be an absolute path or credential-free HTTPS/SSH Git remote")
}

func (m *Manager) checkSpace() error {
	available, err := m.options.FreeBytes(m.base)
	if err != nil {
		return err
	}
	if available < m.options.MinimumFreeBytes {
		return ErrDiskPressure
	}
	return nil
}
func protectWorkspaces(root string) error {
	file, err := acquire(context.Background(), filepath.Join(root, ".gitignore"), true)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return err
	}
	if len(data) == 1<<20 {
		return errors.New("control-root ignore file is too large")
	}
	// Check each rule rather than the file suffix: other writers append
	// their own blocks after ours. A later negation re-exposes the state.
	protected := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "/workspaces/" {
			protected = true
		} else if rule, negated := strings.CutPrefix(line, "!"); negated && strings.Trim(rule, "/") == "workspaces" {
			protected = false
		}
	}
	if protected {
		return nil
	}
	// Append under the file lock so existing rules survive, including negations.
	if _, err := file.WriteString("\n# Dirigent execution workspace state.\n/workspaces/\n"); err != nil {
		return err
	}
	return file.Sync()
}
