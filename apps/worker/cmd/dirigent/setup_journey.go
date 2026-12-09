package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

// proposedSetupCommands are the project setup scripts setup proposes, in
// order. Beyond --skip-server for a Rails bin/setup, setup detects nothing
// else about the repository.
var proposedSetupCommands = []string{"bin/setup-worktree", "bin/setup"}

// skipServerFlag stops a Rails bin/setup from ending in the development
// server, which would hold a task in setup until its deadline.
const skipServerFlag = "--skip-server"

// proposeSetup returns the first project setup script committed at HEAD and
// executable in root, adding --skip-server to a bin/setup that accepts it. A fresh
// workspace contains only committed files.
func proposeSetup(root string) string {
	for _, command := range proposedSetupCommands {
		info, err := os.Stat(filepath.Join(root, command))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		// The committed entry must itself be executable: mode 100755.
		entry, err := exec.Command("git", "-C", root, "ls-tree", "HEAD", "--", command).Output()
		if err != nil || !strings.HasPrefix(string(entry), "100755 blob ") {
			continue
		}
		if command != "bin/setup" {
			return command
		}
		script, err := exec.Command("git", "-C", root, "show", "HEAD:"+command).Output()
		if err == nil && strings.Contains(string(script), skipServerFlag) {
			return command + " " + skipServerFlag
		}
		return command
	}
	return ""
}

// chooseProjectCommands settles the setup and verify commands of a fresh
// control root. Flags win; otherwise setup proposes a project setup script
// and no verify command, which an interactive operator may replace.
func chooseProjectCommands(root string, p *controlroot.Policy, setup, verify *string, reader *bufio.Reader, interactive bool, output io.Writer) error {
	p.Setup = proposeSetup(root)
	if setup != nil {
		p.Setup = strings.TrimSpace(*setup)
	}
	if verify != nil {
		p.Verify = strings.TrimSpace(*verify)
	}
	if interactive {
		for _, choice := range []struct {
			flag, question, help string
			value                *string
			fixed                bool
		}{
			{"setup", "Setup command, run once in each fresh execution workspace", "it prepares dependencies and local configuration like a worktree made by hand", &p.Setup, setup != nil},
			{"verify", "Verify command, run before publishing a change", "without one, CI checks gate published changes", &p.Verify, verify != nil},
		} {
			if choice.fixed {
				continue
			}
			proposal := *choice.value
			shown := proposal
			if shown == "" {
				shown = "none"
			}
			fmt.Fprintf(output, "%s (%s).\nEnter accepts [%s]; type a command, or - for none: ", choice.question, choice.help, shown)
			line, err := reader.ReadString('\n')
			if err != nil && line == "" {
				return fmt.Errorf("%s command selection incomplete; rerun setup or pass --%s", choice.flag, choice.flag)
			}
			switch answer := strings.TrimSpace(line); answer {
			case "":
				*choice.value = proposal
			case "-":
				*choice.value = ""
			default:
				*choice.value = answer
			}
		}
	}
	reportProjectCommands(output, *p)
	return nil
}

const setupServicesRule = "Processes the setup command starts, services included, stop when it returns: verify must start what it needs or use a service already running."

func setupSummary(output io.Writer, p controlroot.Policy) {
	switch p.DevelopmentMode {
	case "automatic":
		fmt.Fprintln(output, "Setup ready for automatic development: ready tickets → verified PRs using project readiness policy → review, actionable feedback and CI repair → promotion for human review → continuing owned-PR care.")
		branch := p.Care.BranchUpdate.Effective()
		fmt.Fprintf(output, "Owned PR target updates: %s; conflict resolution: %s (at most %d attempts / %ds). Unsupported conflicts and exhausted budgets need your input.\n", branch.Strategy, branch.Conflicts, branch.MaxAttempts, branch.TimeoutSeconds)
		fmt.Fprintln(output, "Publication creates durable PR ownership; no per-PR registration or evidence entry is required. Current-head checks still gate readiness; final approval and merge remain human controlled.")
	case "supervised":
		fmt.Fprintln(output, "Setup ready for supervised execution. Automatic ticket pickup and owned-PR care are unavailable in this mode; choose automatic development in browser project settings to adopt them explicitly.")
	case "observation_only":
		fmt.Fprintln(output, "Setup ready for observation only. Publication and maintenance are disabled by project policy; choose automatic development in browser project settings to adopt them explicitly.")
	}
	reportProjectCommands(output, p)
	if p.Setup != "" {
		fmt.Fprintln(output, setupServicesRule)
	}
	fmt.Fprintln(output, "Next: dirigent start. The engine runs detached and restores durable work on restart; attach is optional. Only an installed login service restores it after login. Final merge remains your decision.")
}
