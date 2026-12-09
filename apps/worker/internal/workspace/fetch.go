package workspace

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
)

// FetchCause names why Git could not fetch from origin.
type FetchCause string

const (
	FetchAuthentication FetchCause = "authentication"
	FetchHostKey        FetchCause = "host_key"
	FetchNotFound       FetchCause = "repository_not_found"
	FetchNetwork        FetchCause = "network"
	// FetchTimedOut is a fetch stopped by its own time limit, typically a
	// credential helper or SSH agent waiting for a desktop approval.
	FetchTimedOut FetchCause = "timed_out"
	FetchOther    FetchCause = "other"
)

// DefaultFetchTimeout limits each fetch from origin. Git and ssh cannot
// prompt, but a credential helper or SSH agent can still wait for an approval.
const DefaultFetchTimeout = 2 * time.Minute

// FetchFailed reports a fetch from origin that Git refused, with the cause
// read from Git's own message and the end of that message, or one stopped by
// its time limit.
type FetchFailed struct {
	Origin string
	Cause  FetchCause
	Detail string
	// Limit is the time limit that stopped a FetchTimedOut fetch.
	Limit time.Duration
	Err   error
}

func (e *FetchFailed) Error() string {
	if e.Cause == FetchTimedOut {
		message := fmt.Sprintf("fetching %s: git fetch did not finish within its %s limit and was stopped; a credential helper or SSH agent may be waiting for an approval", e.Origin, e.Limit)
		if e.Detail != "" {
			message += ": " + e.Detail
		}
		return message
	}
	reason := map[FetchCause]string{
		FetchAuthentication: "authentication failed; your Git credentials for this origin are missing or were rejected",
		FetchHostKey:        "ssh does not trust the Git host's key; the host is not yet in known_hosts, or its key differs from the one recorded there",
		FetchNotFound:       "repository not found, or your Git credentials cannot read it",
		FetchNetwork:        "the Git host could not be reached",
	}[e.Cause]
	if reason == "" {
		reason = "git fetch failed"
	}
	if e.Detail == "" {
		return fmt.Sprintf("fetching %s: %s: %v", e.Origin, reason, e.Err)
	}
	return fmt.Sprintf("fetching %s: %s: %s", e.Origin, reason, e.Detail)
}
func (e *FetchFailed) Unwrap() error { return e.Err }

// fetchCauses are matched, in order, against Git's lowercased message. Git,
// curl and ssh word these the same on every platform Dirigent supports.
var fetchCauses = []struct {
	cause    FetchCause
	patterns []string
}{
	{FetchHostKey, []string{"host key verification failed", "remote host identification has changed", "host key is known for"}},
	{FetchAuthentication, []string{"authentication failed", "could not read username", "could not read password", "unable to get password", "terminal prompts disabled", "permission denied (", "permission denied, please try again", "invalid username or password", "access denied", "returned error: 401", "returned error: 403"}},
	{FetchNotFound, []string{"repository not found", "does not appear to be a git repository", "returned error: 404", "' not found", "no such repository", "could not be found"}},
	{FetchNetwork, []string{"could not resolve host", "could not resolve hostname", "name or service not known", "temporary failure in name resolution", "connection refused", "connection timed out", "operation timed out", "network is unreachable", "no route to host", "failed to connect", "connection reset", "early eof"}},
}

// GitCause reads why a Git command that reached a remote failed from Git's
// own message, as for a fetch.
func GitCause(message string) FetchCause { return fetchCause(message) }

// GitDetail keeps the end of Git's message, without credentials in URLs.
func GitDetail(message string) string { return fetchDetail(message) }

func fetchCause(message string) FetchCause {
	message = strings.ToLower(message)
	for _, candidate := range fetchCauses {
		for _, pattern := range candidate.patterns {
			if strings.Contains(message, pattern) {
				return candidate.cause
			}
		}
	}
	return FetchOther
}

var userinfo = regexp.MustCompile(`://[^/@\s]+@`)

// fetchDetail keeps Git's last two message lines, without the askpass refusal
// Dirigent itself causes.
func fetchDetail(message string) string {
	var lines []string
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, "askpass") {
			lines = append(lines, line)
		}
	}
	if len(lines) > 2 {
		lines = lines[len(lines)-2:]
	}
	// Git hides credentials in the URLs it prints; a rewrite's own may not be.
	detail := []rune(userinfo.ReplaceAllString(strings.Join(lines, "; "), "://"))
	if len(detail) > 300 {
		detail = append(detail[:299], '…')
	}
	return string(detail)
}

// repositoryVariables locate a repository. Dirigent names the repository
// itself, so a value left in the developer's environment must not redirect
// its Git commands.
var repositoryVariables = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE", "GIT_PREFIX"}

// messageVariables select the language of Git's messages.
var messageVariables = []string{"LC_ALL", "LC_MESSAGES", "LANGUAGE"}

// promptVariables keep Git and ssh from asking anyone anything: a missing or
// refused credential fails the fetch instead. ssh is told to use an askpass
// program that always refuses, so it neither opens the terminal the engine
// may have been started from nor a desktop dialog.
var promptVariables = [][2]string{{"GIT_TERMINAL_PROMPT", "0"}, {"GIT_ASKPASS", "false"}, {"SSH_ASKPASS", "false"}, {"SSH_ASKPASS_REQUIRE", "force"}}

// remoteEnvironment is the developer environment of the checkout, for Git
// commands that reach origin: the developer's global Git configuration,
// credential helpers, SSH configuration and agent apply as in a terminal.
func (m *Manager) remoteEnvironment(ctx context.Context) ([]string, error) {
	developer, err := devenv.Environment(ctx, m.source, devenv.Task{})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	probed, _ := devenv.Lookup(developer, "SSH_AUTH_SOCK")
	environment := make([]string, 0, len(developer)+len(promptVariables)+1)
	for _, value := range developer {
		name, _, _ := strings.Cut(value, "=")
		if name == "SSH_AUTH_SOCK" || slices.Contains(messageVariables, name) || slices.Contains(repositoryVariables, name) || slices.ContainsFunc(promptVariables, func(prompt [2]string) bool { return prompt[0] == name }) {
			continue
		}
		environment = append(environment, value)
	}
	if socket := agentSocket(probed, os.Getenv("SSH_AUTH_SOCK")); socket != "" {
		environment = append(environment, "SSH_AUTH_SOCK="+socket)
	}
	for _, prompt := range promptVariables {
		environment = append(environment, prompt[0]+"="+prompt[1])
	}
	// Git's messages stay untranslated so their cause can be read.
	return append(environment, "LC_MESSAGES=C"), nil
}

// developerGit is the git a terminal with environment would run.
func developerGit(environment []string) string {
	path, _ := devenv.Lookup(environment, "PATH")
	for _, directory := range filepath.SplitList(path) {
		candidate := filepath.Join(directory, "git")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 && filepath.IsAbs(candidate) {
			return candidate
		}
	}
	return "git"
}

// agentSocket returns the first SSH agent socket that answers. The login
// shell's own wins, as in a terminal, but an agent its startup files started
// was stopped with the environment probe; the engine's agent then serves.
func agentSocket(candidates ...string) string {
	for _, socket := range candidates {
		if socket == "" {
			continue
		}
		connection, err := net.DialTimeout("unix", socket, time.Second)
		if err == nil {
			connection.Close()
			return socket
		}
	}
	return ""
}

// fetch runs git fetch from origin into the developer's repository with
// environment from remoteEnvironment. Repository hooks stay disabled. Each
// fetch has its own time limit; when it passes, the fetch's process group is
// stopped and the fetch is reported as timed out.
func (m *Manager) fetch(ctx context.Context, environment []string, origin string, args ...string) error {
	limited, cancel := context.WithTimeout(ctx, m.options.FetchTimeout)
	defer cancel()
	arguments := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.interactive=false", "fetch"}, args...)
	cmd := exec.Command(developerGit(environment), arguments...)
	// A terminal fetch runs in the checkout, where a relative core.sshCommand
	// or credential helper resolves.
	cmd.Dir = m.source
	cmd.Env = environment
	message := devenv.NewTail(16 << 10)
	cmd.Stdout = io.Discard
	cmd.Stderr = message
	err := taskprocess.Run(limited, cmd)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("fetching %s stopped: %w", origin, err)
	}
	if limited.Err() != nil {
		return &FetchFailed{Origin: origin, Cause: FetchTimedOut, Detail: fetchDetail(message.String()), Limit: m.options.FetchTimeout, Err: err}
	}
	return &FetchFailed{Origin: origin, Cause: fetchCause(message.String()), Detail: fetchDetail(message.String()), Err: err}
}
