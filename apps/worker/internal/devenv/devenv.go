// Package devenv runs commands in an execution workspace with the environment
// the developer has in a terminal in that directory.
//
// Dirigent may be started from a shell or by the login service, whose
// environment is minimal. Either way, each command first asks the developer's
// login shell, started interactively in the command's directory, for its
// environment. Shell startup files and version managers such as mise, asdf or
// nvm therefore select the same PATH and runtime versions a terminal opened in
// that directory would.
package devenv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
)

// Variables Dirigent exports to every command it runs in an execution
// workspace, so a project's own scripts can find the developer's checkout and
// derive per-task names such as a test database suffix.
const (
	WorkspaceVariable = "DIRIGENT_WORKSPACE"
	SourceVariable    = "DIRIGENT_SOURCE_CHECKOUT"
	TaskVariable      = "DIRIGENT_TASK_ID"
)

// withheld are Dirigent's own credentials. They authorize the controller, not
// the developer, so they never reach a project command or an agent.
var withheld = []string{"DIRIGENT_GITHUB_TOKEN", "DIRIGENT_OWNED_PROCESS"}

const (
	marker            = "__DIRIGENT_ENVIRONMENT__"
	maximumProbeBytes = 8 << 20
	// environmentCommand makes this binary print its environment, NUL
	// separated, so the probe does not depend on the platform's env(1).
	environmentCommand = "__dirigent_environment"
)

// ProbeTimeout bounds one read of the developer's environment. A login shell
// can take tens of seconds when a version manager waits for its lock.
const ProbeTimeout = time.Minute

func init() {
	if len(os.Args) != 2 || os.Args[1] != environmentCommand {
		return
	}
	for _, value := range os.Environ() {
		os.Stdout.WriteString(value + "\x00")
	}
	os.Exit(0)
}

// EnvironmentError reports that the developer's environment could not be
// read; no project command or agent turn ran.
type EnvironmentError struct {
	Shell, Dir string
	Err        error
}

func (e *EnvironmentError) Error() string {
	return fmt.Sprintf("cannot read the developer's environment from %s started in %s; check the shell's startup files: %v", e.Shell, e.Dir, e.Err)
}
func (e *EnvironmentError) Unwrap() error { return e.Err }

// dumpCommand prints the environment after the marker.
func dumpCommand() string {
	executable, err := os.Executable()
	if err != nil {
		return "env -0"
	}
	return "'" + strings.ReplaceAll(executable, "'", `'\''`) + "' " + environmentCommand
}

// Task names one execution workspace: its path, the developer's checkout it
// was made from, and the task it belongs to.
type Task struct {
	Workspace, Source, TaskID string
}

// Variables returns the exported names for task.
func (task Task) Variables() []string {
	var variables []string
	for _, pair := range [][2]string{{WorkspaceVariable, task.Workspace}, {SourceVariable, task.Source}, {TaskVariable, task.TaskID}} {
		if pair[1] != "" {
			variables = append(variables, pair[0]+"="+pair[1])
		}
	}
	return variables
}

// Shell is the developer's login shell: $SHELL, else the account database,
// else /bin/sh.
func Shell() string {
	if shell := os.Getenv("SHELL"); filepath.IsAbs(shell) {
		return shell
	}
	if shell := accountShell(); filepath.IsAbs(shell) {
		return shell
	}
	return "/bin/sh"
}

func accountShell() string {
	if runtime.GOOS == "darwin" {
		user := os.Getenv("USER")
		if user == "" {
			return ""
		}
		output, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+user, "UserShell").Output()
		if err != nil {
			return ""
		}
		_, shell, _ := strings.Cut(strings.TrimSpace(string(output)), ":")
		return strings.TrimSpace(shell)
	}
	file, err := os.Open("/etc/passwd")
	if err != nil {
		return ""
	}
	defer file.Close()
	uid := strconv.Itoa(os.Getuid())
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), ":")
		if len(fields) == 7 && fields[2] == uid {
			return fields[6]
		}
	}
	return ""
}

// Environment returns the environment of an interactive login shell started in
// dir, with task's variables exported. Processes started by shell startup files
// are stopped with the probe.
func Environment(ctx context.Context, dir string, task Task) ([]string, error) {
	shell := Shell()
	base := session(os.Environ())
	base = append(base, "PWD="+dir)
	base = append(base, task.Variables()...)
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	output := &boundedBuffer{limit: maximumProbeBytes}
	cmd := exec.Command(shell, "-l", "-i", "-c", "echo "+marker+"; "+dumpCommand())
	cmd.Dir = dir
	cmd.Env = base
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	// An interactive shell takes over a controlling terminal for job control,
	// and from a background process group the kernel stops it. A new session
	// has no controlling terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err := taskprocess.Run(ctx, cmd)
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(ctxErr, context.DeadlineExceeded) {
		return nil, ctxErr
	}
	data := output.Bytes()
	index := bytes.LastIndex(data, []byte(marker+"\n"))
	// Every entry ends with NUL, so a complete dump does too.
	if output.overflow || index < 0 || !bytes.HasSuffix(data, []byte{0}) {
		if err == nil {
			err = errors.New("no environment reported")
		}
		return nil, &EnvironmentError{Shell: shell, Dir: dir, Err: err}
	}
	environment := filtered(strings.Split(strings.TrimSuffix(string(data[index+len(marker)+1:]), "\x00"), "\x00"))
	environment = append(environment, "PWD="+dir)
	return append(environment, task.Variables()...), nil
}

// sessionVariables are what a terminal inherits from the desktop or login
// session before its shell starts. Anything else in the engine's environment,
// such as variables exported in the shell that started it, is not passed on:
// the login shell's startup files supply the rest.
var sessionVariables = []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH", "LANG", "LANGUAGE", "TERM", "TMPDIR", "DISPLAY", "WAYLAND_DISPLAY", "SSH_AUTH_SOCK", "DBUS_SESSION_BUS_ADDRESS"}

func session(environment []string) []string {
	var result []string
	for _, value := range environment {
		name, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "XDG_") || slices.Contains(sessionVariables, name) {
			result = append(result, value)
		}
	}
	return result
}

// filtered drops Dirigent's own credentials, shell bookkeeping, and the
// variables Environment sets itself.
func filtered(environment []string) []string {
	result := make([]string, 0, len(environment))
	for _, value := range environment {
		name, _, ok := strings.Cut(value, "=")
		if !ok || name == "" || name == "_" || name == "PWD" || name == "OLDPWD" || name == "SHLVL" || name == WorkspaceVariable || name == SourceVariable || name == TaskVariable {
			continue
		}
		skip := false
		for _, secret := range withheld {
			skip = skip || name == secret
		}
		if !skip {
			result = append(result, value)
		}
	}
	return result
}

// Command prepares script to run through the developer's shell in task's
// workspace, with the developer's environment.
func Command(ctx context.Context, task Task, script string) (*exec.Cmd, error) {
	environment, err := Environment(ctx, task.Workspace, task)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(Shell(), "-c", script)
	cmd.Dir = task.Workspace
	cmd.Env = environment
	return cmd, nil
}

// Run runs script in task's workspace and streams its combined output. Every
// process it starts, including detached services, is stopped when it returns.
// A script that ran and failed returns an *exec.ExitError.
func Run(ctx context.Context, task Task, script string, output io.Writer) error {
	cmd, err := Command(ctx, task, script)
	if err != nil {
		return err
	}
	if output == nil {
		output = io.Discard
	}
	cmd.Stdout = output
	cmd.Stderr = output
	return taskprocess.Run(ctx, cmd)
}

// Check runs a verify command and, when it fails, returns a bounded JSON
// diagnostic with the command, its error and the end of its output for an
// agent's repair turn. The complete output still streams to output.
func Check(ctx context.Context, task Task, command string, output io.Writer) ([]byte, error) {
	tail := NewTail(DiagnosticOutputLimit)
	writer := io.Writer(tail)
	if output != nil {
		writer = io.MultiWriter(output, tail)
	}
	err := Run(ctx, task, command, writer)
	if err == nil {
		return nil, nil
	}
	diagnostic, _ := json.Marshal(struct {
		Command    string `json:"command"`
		Error      string `json:"error"`
		OutputTail string `json:"output_tail"`
	}{command, err.Error(), tail.String()})
	return diagnostic, err
}

// DiagnosticOutputLimit bounds the command output kept for a repair turn.
const DiagnosticOutputLimit = 16 << 10

// secretNameParts mark a variable whose value is a credential, such as
// GH_TOKEN, AWS_SECRET_ACCESS_KEY or DATABASE_PASSWORD.
var secretNameParts = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "ACCESS_KEY", "PRIVATE_KEY", "CREDENTIAL", "AUTH"}

// minimumSecretLength keeps short values such as "1" from redacting
// unrelated output.
const minimumSecretLength = 8

// Secrets returns the values of the credential variables in environment, for
// redacting output of commands and agent turns that ran with it.
func Secrets(environment []string) []string {
	var secrets []string
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || len(value) < minimumSecretLength {
			continue
		}
		upper := strings.ToUpper(name)
		for _, part := range secretNameParts {
			if strings.Contains(upper, part) {
				secrets = append(secrets, value)
				break
			}
		}
	}
	return secrets
}

// GHToken returns the gh login's token, finding gh on the environment's PATH,
// or nothing when gh is absent or signed out.
func GHToken(ctx context.Context, environment []string) []string {
	path, _ := Lookup(environment, "PATH")
	for _, directory := range filepath.SplitList(path) {
		gh := filepath.Join(directory, "gh")
		if info, err := os.Stat(gh); err != nil || info.IsDir() || info.Mode()&0111 == 0 {
			continue
		}
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		command := exec.CommandContext(bounded, gh, "auth", "token")
		command.Env = environment
		if token, err := command.Output(); err == nil && strings.TrimSpace(string(token)) != "" {
			return []string{strings.TrimSpace(string(token))}
		}
		return nil
	}
	return nil
}

// Lookup returns the value of name in environment.
func Lookup(environment []string, name string) (string, bool) {
	for index := len(environment) - 1; index >= 0; index-- {
		if key, value, ok := strings.Cut(environment[index], "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

type boundedBuffer struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		b.overflow = true
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// Tail keeps the last bytes written, for failure diagnostics. The complete
// stream still goes to the task's output.
type Tail struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

// NewTail keeps at most limit bytes.
func NewTail(limit int) *Tail { return &Tail{limit: limit} }

func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if n >= t.limit {
		t.data = append(t.data[:0], p[n-t.limit:]...)
		return n, nil
	}
	if len(t.data)+n > t.limit {
		t.data = t.data[len(t.data)+n-t.limit:]
	}
	t.data = append(t.data, p...)
	return n, nil
}

func (t *Tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.data), "�")
}
