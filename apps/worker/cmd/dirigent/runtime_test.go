package main

import (
	"runtime"
	"runtime/debug"
	"testing"
)

func TestRuntimeBudgetsRespectOperatorSettingsAndCommandLifetime(t *testing.T) {
	defaultMemory := int64(12 << 20)
	if runtime.GOOS == "darwin" {
		defaultMemory = 14 << 20
	}
	processors := runtime.GOMAXPROCS(0)
	limit := debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		runtime.GOMAXPROCS(processors)
		debug.SetMemoryLimit(limit)
	})
	for _, test := range []struct {
		name, command, cpuOverride, memoryOverride string
		initialCPU, wantCPU                        int
		wantMemory                                 int64
	}{
		{"engine defaults", "engine", "", "", 4, 2, defaultMemory},
		{"attach defaults", "attach", "", "", 4, 2, defaultMemory},
		{"start defaults", "start", "", "", 4, 2, defaultMemory},
		{"single processor", "engine", "", "", 1, 1, defaultMemory},
		{"CPU override", "engine", "4", "", 4, 4, defaultMemory},
		{"memory override", "engine", "", "48MiB", 4, 2, 48 << 20},
		{"both overrides", "attach", "4", "48MiB", 4, 4, 48 << 20},
		{"transient status", "status", "", "", 4, 4, 48 << 20},
		{"transient update", "update", "", "", 4, 4, 48 << 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GOMAXPROCS", test.cpuOverride)
			t.Setenv("GOMEMLIMIT", test.memoryOverride)
			runtime.GOMAXPROCS(test.initialCPU)
			debug.SetMemoryLimit(48 << 20)
			configureRuntime(test.command)
			if got := runtime.GOMAXPROCS(0); got != test.wantCPU {
				t.Fatalf("GOMAXPROCS = %d, want %d", got, test.wantCPU)
			}
			if got := debug.SetMemoryLimit(-1); got != test.wantMemory {
				t.Fatalf("memory limit = %d, want %d", got, test.wantMemory)
			}
		})
	}
}
