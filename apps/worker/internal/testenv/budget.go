package testenv

import (
	"os"
	"testing"
)

// SkipTimingBudgets is exported by bin/verify, which Dirigent runs as this
// repository's verify command. CI never sets it.
const SkipTimingBudgets = "DIRIGENT_SKIP_TIMING_BUDGETS"

// TimingBudget skips tests whose assertions depend on host speed. Task
// verification often shares a loaded host with other work, so these budgets
// are enforced only in CI and ordinary local runs.
func TimingBudget(t testing.TB) {
	t.Helper()
	if os.Getenv(SkipTimingBudgets) != "" {
		t.Skipf("wall-clock budget runs in CI only; %s is set by bin/verify", SkipTimingBudgets)
	}
}
