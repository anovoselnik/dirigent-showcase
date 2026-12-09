package prcare

import (
	"io"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestFailureScannerNamesFailingTestsAndTheFirstError(t *testing.T) {
	for name, tc := range map[string]struct{ output, want string }{
		"go": {
			output: "ok  \tpkg/a\t0.1s\n--- FAIL: TestSetup (0.20s)\n    setup_test.go:42: worker did not start\nFAIL\nFAIL\tpkg/b\t0.3s\n--- FAIL: TestStatus (0.01s)\n    status_test.go:9: wrong status\n",
			want:   "Failing tests: TestSetup, TestStatus. First error: setup_test.go:42: worker did not start",
		},
		"pytest": {
			output: "E   AssertionError: boom\n=== short test summary info ===\nFAILED tests/test_app.py::test_start - AssertionError: boom\nFAILED tests/test_app.py::test_stop - KeyError: 'x'\n==== 2 failed, 3 passed in 0.12s ====\n",
			want:   "Failing tests: tests/test_app.py::test_start, tests/test_app.py::test_stop. First error: AssertionError: boom",
		},
		"pytest-without-message": {
			output: "FAILED tests/test_app.py::test_start\n==== 1 failed, 3 passed in 0.12s ====\n",
			want:   "Failing tests: tests/test_app.py::test_start",
		},
		"rspec": {
			output: "Failed examples:\n\nrspec ./spec/worker_spec.rb:12 # Worker starts the engine\n",
			want:   "Failing tests: ./spec/worker_spec.rb:12. First error: Worker starts the engine",
		},
		"no-tests": {
			output: "\x1b[31mInspecting 120 files\x1b[0m\napp/models/task.rb:3:1: C: Layout/EmptyLines\n\n120 files inspected, 1 offense detected\n",
			want:   "Output ends: Inspecting 120 files | app/models/task.rb:3:1: C: Layout/EmptyLines | 120 files inspected, 1 offense detected",
		},
		"many-tests": {
			output: strings.Repeat("--- FAIL: TestA (0s)\n--- FAIL: TestB (0s)\n--- FAIL: TestC (0s)\n--- FAIL: TestD (0s)\n--- FAIL: TestE (0s)\n--- FAIL: TestF (0s)\n--- FAIL: TestG (0s)\n", 2),
			want:   "Failing tests: TestA, TestB, TestC, TestD, TestE and 2 more",
		},
	} {
		t.Run(name, func(t *testing.T) {
			scanner := newFailureScanner()
			_, _ = io.WriteString(scanner, tc.output)
			scanner.Close()
			if got := scanner.describe(); got != tc.want {
				t.Fatalf("describe() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVerificationCarriesTreesThatPassedInThisPass(t *testing.T) {
	v := &verification{passed: map[string]bool{}, earlier: []string{"old", "feedback"}}
	v.pass("feedback")
	v.pass("promoted")
	carried := v.carried([]workerapi.Evidence{{Reference: verifiedTreeReference + "promoted"}})
	got := []string{}
	for _, e := range carried {
		got = append(got, strings.TrimPrefix(e.Reference, verifiedTreeReference))
	}
	if strings.Join(got, ",") != "feedback,old" {
		t.Fatalf("carried trees = %v, want feedback,old", got)
	}
}
