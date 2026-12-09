package prcare

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// verifiedTreeReference marks outcome evidence naming a source tree the verify
// command passed on. The next pass reads it back from the task's previous
// outcome, so a failure on a tree that passed before is retried once.
const verifiedTreeReference = "verified-tree:"

// earlierTrees bounds the trees that passed in earlier passes and are carried
// from one outcome to the next.
const earlierTrees = 3

// verification is one care pass's verify runs, by source tree. A tree that
// passed in this pass, whether the controller or the care agent's verify
// wrapper ran it, is not verified again.
type verification struct {
	command string
	// earlier are trees that passed in earlier passes, most recent first.
	earlier []string
	passed  map[string]bool
	// order lists the trees that passed in this pass, most recent first.
	order []string
	// wrapper runs the verify command for the care agent and appends each tree
	// it passed on to record.
	wrapper, record string
}

func newVerification(command string, task MaintenanceTask) *verification {
	v := &verification{command: command, passed: map[string]bool{}}
	previous, ok := task.(interface {
		PreviousEvidence(string) []workerapi.Evidence
	})
	if !ok {
		return v
	}
	for _, evidence := range previous.PreviousEvidence(verifiedTreeReference) {
		tree := strings.TrimPrefix(evidence.Reference, verifiedTreeReference)
		if tree != "" && !slices.Contains(v.earlier, tree) && len(v.earlier) < earlierTrees {
			v.earlier = append(v.earlier, tree)
		}
	}
	return v
}

// prepareWrapper writes the verify wrapper the care agent runs in lease's
// workspace. Without it the agent runs the verify command directly and the
// controller verifies the tree itself.
func (v *verification) prepareWrapper(scratch string, lease *workspace.Lease) {
	if v.command == "" || scratch == "" {
		return
	}
	directory, err := os.MkdirTemp(scratch, "verify-")
	if err != nil {
		return
	}
	record := filepath.Join(directory, "passed")
	wrapper := filepath.Join(directory, "verify")
	script := "#!/bin/sh\n" +
		"# Runs the project's verify command for a Dirigent care pass and records\n" +
		"# the source tree it passed on, so the controller does not verify that\n" +
		"# tree again.\n" +
		"cd " + shellQuote(lease.Path()) + " || exit 1\n" +
		"tree() " + workspace.TreeScript + "\n" +
		"before=$(tree 2>/dev/null)\n" +
		shellQuote(devenv.Shell()) + " -c " + shellQuote(v.command) + "\n" +
		"status=$?\n" +
		"if [ \"$status\" -eq 0 ] && [ -n \"$before\" ] && [ \"$(tree 2>/dev/null)\" = \"$before\" ]; then\n" +
		"  printf '%s\\n' \"$before\" >> " + shellQuote(record) + "\n" +
		"fi\n" +
		"exit \"$status\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		return
	}
	v.wrapper, v.record = wrapper, record
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// passedNow reports whether tree passed earlier in this pass.
func (v *verification) passedNow(tree string) bool {
	if v.passed[tree] {
		return true
	}
	if v.record == "" {
		return false
	}
	data, err := os.ReadFile(v.record)
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(data), "\n"), tree)
}

// pass records that tree passed in this pass.
func (v *verification) pass(tree string) {
	if tree == "" {
		return
	}
	v.passed[tree] = true
	v.order = slices.Insert(slices.DeleteFunc(v.order, func(t string) bool { return t == tree }), 0, tree)
}

// carried returns evidence for the trees outcome does not name yet: those
// that passed in this pass, wherever verify ran (repair, feedback reply,
// draft promotion or merge readiness), then the earlier ones, so the next pass
// retries a failure on any of them once.
func (v *verification) carried(outcome []workerapi.Evidence) []workerapi.Evidence {
	carried := []workerapi.Evidence{}
	named := func(tree string) bool {
		return slices.ContainsFunc(outcome, func(e workerapi.Evidence) bool { return e.Reference == verifiedTreeReference+tree }) ||
			slices.ContainsFunc(carried, func(e workerapi.Evidence) bool { return e.Reference == verifiedTreeReference+tree })
	}
	for _, tree := range v.order {
		if !named(tree) {
			carried = append(carried, workerapi.Evidence{Kind: workerapi.EvidenceObservation, Result: workerapi.EvidenceInformational, Summary: "Verify command passed on this tree in this care pass", Reference: verifiedTreeReference + tree})
		}
	}
	for _, tree := range v.earlier {
		if !named(tree) {
			carried = append(carried, workerapi.Evidence{Kind: workerapi.EvidenceObservation, Result: workerapi.EvidenceInformational, Summary: "Verify command passed on this tree in an earlier care pass", Reference: verifiedTreeReference + tree})
		}
	}
	return carried
}

// check verifies the workspace's current tree once per pass. A failure on a
// tree that passed in an earlier pass is run once more: a pass on the rerun
// is reported as a possibly flaky failure instead of blocking the PR. A
// failure blocks the pass with the failing tests and the first error; a stop
// interrupts it. Without a verify command, CI is the only gate.
func (c MaintenanceController) check(ctx context.Context, v *verification, lease *workspace.Lease, label string) ([]workerapi.Evidence, *workerapi.Outcome, error) {
	if v.command == "" {
		return nil, nil, nil
	}
	tree, err := lease.Tree(ctx)
	if stopped := interrupted(ctx); stopped != nil {
		return nil, nil, stopped
	}
	if err != nil {
		tree = ""
	}
	reference := ""
	if tree != "" {
		reference = verifiedTreeReference + tree
	}
	passed := func(summary string) []workerapi.Evidence {
		v.pass(tree)
		return []workerapi.Evidence{{Kind: workerapi.EvidenceTest, Result: workerapi.EvidencePassed, Summary: summary, Reference: reference}}
	}
	if tree != "" && v.passedNow(tree) {
		return passed(label + " verify command already passed on this tree in this pass"), nil, nil
	}
	c.stage("verifying")
	failure, err := c.runVerify(ctx, lease)
	if err == nil {
		return passed(label + " verify command passed"), nil, nil
	}
	if stopped := interrupted(ctx); stopped != nil {
		return nil, nil, stopped
	}
	if tree != "" && slices.Contains(v.earlier, tree) {
		c.activity(label + " verify command failed on a tree that passed before; running it once more")
		_, again := c.runVerify(ctx, lease)
		if again == nil {
			evidence := passed(label + " verify command passed on a rerun")
			flaky := bounded(label+" verify command failed once on a tree that passed before and passed on a rerun; possibly flaky. "+c.redact(failure.describe()), 300)
			return append([]workerapi.Evidence{{Kind: workerapi.EvidenceTest, Result: workerapi.EvidenceWarning, Summary: flaky}}, evidence...), nil, nil
		}
		if stopped := interrupted(ctx); stopped != nil {
			return nil, nil, stopped
		}
		label += " verify command failed twice on a tree that passed before"
	} else {
		label += " verify command failed"
	}
	out := c.verifyFailed(label, failure)
	return nil, &out, nil
}

func (c MaintenanceController) runVerify(ctx context.Context, lease *workspace.Lease) (*failureScanner, error) {
	scanner := newFailureScanner()
	output := io.Writer(scanner)
	if c.Output != nil {
		output = io.MultiWriter(c.Output, scanner)
	}
	err := devenv.Run(ctx, lease.Task(), c.VerifyCommand, output)
	scanner.Close()
	return scanner, err
}

// verifyFailed blocks the pass with the failing tests and the first error, so
// the handoff says what failed without the activity log.
func (c MaintenanceController) verifyFailed(reason string, failure *failureScanner) workerapi.Outcome {
	detail := c.redact(failure.describe())
	summary := reason
	if detail != "" {
		summary += ". " + detail
	}
	return workerapi.Outcome{
		Summary:  "PR care needs human attention",
		Handoff:  &workerapi.Handoff{Summary: bounded(summary, 500), UnresolvedAction: bounded(reason+failure.namesSuffix(), 300)},
		Evidence: []workerapi.Evidence{{Kind: workerapi.EvidenceTest, Result: workerapi.EvidenceFailed, Summary: bounded(summary, 300)}},
	}
}

func (c MaintenanceController) redact(text string) string {
	if c.Redact != nil {
		return c.Redact(text)
	}
	return text
}

func bounded(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit-3], "") + "..."
}

// Failing test markers of common runners: Go, Minitest, RSpec and pytest.
var (
	goFailure       = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
	minitestFailure = regexp.MustCompile(`^([A-Z][\w:]*#test_\S+?)(?: \[[^\]]*\])?:$`)
	rspecFailure    = regexp.MustCompile(`^rspec (\S+:\d+) # (.+)$`)
	pytestFailure   = regexp.MustCompile(`^FAILED (\S+)(?: - (.+))?$`)
	// goPackageResult ends a Go failure's message.
	goPackageResult = regexp.MustCompile(`^(FAIL|ok)(\s|$)`)
	ansiEscape      = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")
)

const (
	failingTestNames = 5
	excerptLines     = 4
	excerptBytes     = 240
	tailLines        = 6
)

// failureScanner reads verify output line by line, keeping the names of
// failing tests, the first error after the first failure and the last lines
// for output that names no test.
type failureScanner struct {
	mu      sync.Mutex
	writer  *io.PipeWriter
	done    chan struct{}
	names   []string
	more    map[string]bool
	excerpt []string
	// collecting counts excerpt lines still to take after the first failure.
	collecting int
	started    bool
	tail       []string
}

func newFailureScanner() *failureScanner {
	reader, writer := io.Pipe()
	s := &failureScanner{writer: writer, done: make(chan struct{}), more: map[string]bool{}}
	go func() {
		defer close(s.done)
		lines := bufio.NewScanner(reader)
		lines.Buffer(make([]byte, 64<<10), 1<<20)
		for lines.Scan() {
			s.line(lines.Text())
		}
		_, _ = io.Copy(io.Discard, reader)
	}()
	return s
}

func (s *failureScanner) Write(p []byte) (int, error) { return s.writer.Write(p) }

// Close finishes reading the output already written.
func (s *failureScanner) Close() {
	_ = s.writer.Close()
	<-s.done
}

func (s *failureScanner) line(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := strings.TrimRight(ansiEscape.ReplaceAllString(raw, ""), " \t\r")
	if name := failingTest(text); name != "" {
		if !slices.Contains(s.names, name) {
			if len(s.names) < failingTestNames {
				s.names = append(s.names, name)
			} else {
				s.more[name] = true
			}
		}
		if !s.started {
			s.started, s.collecting = true, excerptLines
			// RSpec and pytest summary lines carry their own error; the lines
			// after them are further summaries or the session result banner.
			if match := rspecFailure.FindStringSubmatch(text); match != nil {
				s.excerpt, s.collecting = []string{match[2]}, 0
			} else if match := pytestFailure.FindStringSubmatch(text); match != nil {
				s.collecting = 0
				if match[2] != "" {
					s.excerpt = []string{match[2]}
				}
			}
		}
		return
	}
	if strings.TrimSpace(text) != "" {
		s.tail = append(s.tail, strings.TrimSpace(text))
		if len(s.tail) > tailLines {
			s.tail = s.tail[1:]
		}
	}
	if s.collecting == 0 {
		return
	}
	if strings.TrimSpace(text) == "" || goPackageResult.MatchString(text) {
		if len(s.excerpt) > 0 || goPackageResult.MatchString(text) {
			s.collecting = 0
		}
		return
	}
	s.excerpt = append(s.excerpt, strings.TrimSpace(text))
	s.collecting--
}

func failingTest(text string) string {
	if match := goFailure.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	if match := minitestFailure.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	if match := rspecFailure.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	if match := pytestFailure.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return ""
}

func (s *failureScanner) failingTests() string {
	if len(s.names) == 0 {
		return ""
	}
	names := strings.Join(s.names, ", ")
	if len(s.more) > 0 {
		names += fmt.Sprintf(" and %d more", len(s.more))
	}
	return names
}

// namesSuffix names the failing tests for a bounded action line.
func (s *failureScanner) namesSuffix() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if names := s.failingTests(); names != "" {
		return ": " + names
	}
	return ""
}

// describe names the failing tests and quotes the first error, or the end of
// the output when it names no test.
func (s *failureScanner) describe() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if names := s.failingTests(); names != "" {
		text := "Failing tests: " + names
		if len(s.excerpt) > 0 {
			text += ". First error: " + bounded(strings.Join(s.excerpt, " | "), excerptBytes)
		}
		return text
	}
	if len(s.tail) == 0 {
		return ""
	}
	return "Output ends: " + bounded(strings.Join(s.tail, " | "), excerptBytes)
}
