package main

import (
	"os"
	"path/filepath"
	"reflect"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"testing"
)

func TestProjectDevelopmentOverridesOnlyLocalAuthority(t *testing.T) {
	for _, mode := range []string{"automatic", "supervised", "observation_only"} {
		t.Run(mode, func(t *testing.T) {
			local := controlroot.Default("https://rails.example", 140, "acme/widget")
			local.Implementation = controlroot.ImplementationPolicy{Providers: []controlroot.ProviderPolicy{{Name: "claude", Model: "local-model"}}, TimeoutSeconds: 600}
			effective, err := effectiveDevelopmentPolicy(local, mode)
			if err != nil {
				t.Fatal(err)
			}
			if effective.Implementation.Enabled != (mode == "automatic" || mode == "supervised") || effective.Implementation.Automatic != (mode == "automatic") {
				t.Fatalf("wrong effective authority: %+v", effective.Implementation)
			}
			if !reflect.DeepEqual(effective.Implementation.Providers, []controlroot.ProviderPolicy{{Name: "claude", Model: "local-model"}}) {
				t.Fatal("project mode changed execution settings")
			}
			if mode == "automatic" {
				if effective.Care.Mode != "maintenance" || !effective.Care.Maintenance.AutomaticOwned || effective.Care.Skill != "builtin:babysit-pr" || len(effective.Care.AllowedPullRequests) != 0 || effective.Care.Maintenance.ShadowEvidenceSHA != "" {
					t.Fatalf("automatic care lacks trusted execution prerequisites: %+v", effective.Care)
				}
				if !reflect.DeepEqual(effective.Care.Providers, effective.Implementation.Providers) {
					t.Fatalf("care without its own providers did not inherit implementation providers: %+v", effective.Care.Providers)
				}
			}
			local.Implementation.Enabled, local.Implementation.Automatic = true, true
			effective, err = effectiveDevelopmentPolicy(local, "observation_only")
			if err != nil || effective.Implementation.Enabled || effective.Implementation.Automatic || effective.Care.Mode != "disabled" {
				t.Fatal("local flags broadened project authority")
			}
		})
	}
}

// Without a verify command a project still develops automatically: CI is the
// gate.
func TestAutomaticProjectNeedsNoVerifyCommand(t *testing.T) {
	local := controlroot.Default("https://rails.example", 140, "acme/widget")
	if effective, err := effectiveDevelopmentPolicy(local, "automatic"); err != nil || !effective.Implementation.Automatic || effective.Care.Mode != "maintenance" {
		t.Fatalf("project without a verify command blocked: %+v %v", effective, err)
	}
	if _, err := effectiveDevelopmentPolicy(local, "unsupported"); err == nil {
		t.Fatal("unknown authority accepted")
	}
}

func TestImplementationTimeoutDefaultsAndCeiling(t *testing.T) {
	local := controlroot.Default("https://rails.example", 140, "acme/widget")
	local.Implementation = controlroot.ImplementationPolicy{}
	effective, err := effectiveDevelopmentPolicy(local, "automatic")
	if err != nil || effective.Implementation.TimeoutSeconds != 900 || effective.Care.TimeoutSeconds != 900 {
		t.Fatalf("default timeouts: %+v %+v %v", effective.Implementation, effective.Care, err)
	}
	local.Implementation.TimeoutSeconds = 3600
	effective, err = effectiveDevelopmentPolicy(local, "automatic")
	if err != nil || effective.Implementation.TimeoutSeconds != 3600 || effective.Care.TimeoutSeconds != 1800 {
		t.Fatalf("slow-verification ceiling: impl=%d care=%d err=%v", effective.Implementation.TimeoutSeconds, effective.Care.TimeoutSeconds, err)
	}
	local.Implementation.TimeoutSeconds = 3601
	if _, err := effectiveDevelopmentPolicy(local, "supervised"); err == nil {
		t.Fatal("implementation timeout above 3600 seconds accepted")
	}
}

func TestProjectPolicyDiscardsLocalMaintenanceAuthority(t *testing.T) {
	local := controlroot.Default("https://rails.example", 141, "acme/widget")
	local.Implementation = controlroot.ImplementationPolicy{TimeoutSeconds: 600}
	local.Care.Maintenance.ShadowEvidenceSHA = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	local.Care.Maintenance.Authors = []string{"operator"}
	local.Care.AllowedPullRequests = []int64{12}
	effective, err := effectiveDevelopmentPolicy(local, "automatic")
	if err != nil || effective.Care.Maintenance.ShadowEvidenceSHA != "" || len(effective.Care.Maintenance.Authors) != 0 || len(effective.Care.AllowedPullRequests) != 0 {
		t.Fatal("local maintenance authority survived project composition", err)
	}
	effective, err = effectiveDevelopmentPolicy(local, "supervised")
	if err != nil || effective.Care.Mode != "disabled" || effective.Care.Maintenance.ShadowEvidenceSHA != "" || len(effective.Care.AllowedPullRequests) != 0 {
		t.Fatal("supervised mode retained local care authority", err)
	}
}

func TestProjectBranchPolicyOverridesLocalAuthority(t *testing.T) {
	local := controlroot.Default("https://rails.example", 142, "acme/widget")
	local.Implementation = controlroot.ImplementationPolicy{TimeoutSeconds: 600}
	local.Care.BranchUpdate = controlroot.BranchUpdatePolicy{Strategy: "rebase", OwnedPullRequests: []int64{12}}
	for _, strategy := range []workerv1.ProjectBranchUpdatePolicyStrategy{"rebase", "merge", "manual"} {
		central := &workerv1.ProjectBranchUpdatePolicy{Strategy: strategy, Conflicts: "agent", MaxAttempts: 3, TimeoutSeconds: 600}
		effective, err := effectiveDevelopmentPolicy(local, "automatic", central)
		if err != nil {
			t.Fatal(err)
		}
		if effective.Care.BranchUpdate.Strategy != string(strategy) || effective.Care.BranchUpdate.MaxAttempts != 3 || effective.Care.BranchUpdate.TimeoutSeconds != 600 || len(effective.Care.BranchUpdate.OwnedPullRequests) != 0 {
			t.Fatalf("local authority overrode project: %+v", effective.Care.BranchUpdate)
		}
	}
	effective, err := effectiveDevelopmentPolicy(local, "automatic", nil)
	if err != nil || effective.Care.BranchUpdate.Effective().Strategy != "manual" {
		t.Fatal("old API granted local rewrite authority", err)
	}
	central := &workerv1.ProjectBranchUpdatePolicy{Strategy: "rebase", Conflicts: "agent", MaxAttempts: 0, TimeoutSeconds: 600}
	if _, err := effectiveDevelopmentPolicy(local, "automatic", central); err == nil {
		t.Fatal("unbounded project policy accepted")
	}
}

func TestImplementationProvidersDefaultToClaudeOpusAndKeepExplicitCare(t *testing.T) {
	local := controlroot.Default("https://rails.example", 143, "acme/widget")
	local.Implementation = controlroot.ImplementationPolicy{TimeoutSeconds: 600}
	local.Care.Providers = []controlroot.ProviderPolicy{{Name: "claude", Model: "care-model"}}
	effective, err := effectiveDevelopmentPolicy(local, "automatic")
	if err != nil {
		t.Fatal(err)
	}
	opus := []controlroot.ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}
	if !reflect.DeepEqual(effective.Implementation.Providers, opus) || !reflect.DeepEqual(effective.Care.Providers, local.Care.Providers) {
		t.Fatalf("implementation=%+v care=%+v", effective.Implementation.Providers, effective.Care.Providers)
	}
	// Codex stays selectable for either kind of task.
	local.Implementation.Providers = []controlroot.ProviderPolicy{{Name: "codex", Model: "implementation-model"}}
	local.Care.Providers = nil
	effective, err = effectiveDevelopmentPolicy(local, "automatic")
	if err != nil || !reflect.DeepEqual(effective.Implementation.Providers, local.Implementation.Providers) || !reflect.DeepEqual(effective.Care.Providers, local.Implementation.Providers) {
		t.Fatalf("explicit Codex replaced: implementation=%+v care=%+v %v", effective.Implementation.Providers, effective.Care.Providers, err)
	}
}

func TestUnconfiguredProvidersUseClaudeOpusForImplementationAndCare(t *testing.T) {
	opus := []controlroot.ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}
	local := controlroot.Default("https://rails.example", 143, "acme/widget")
	local.Implementation = controlroot.ImplementationPolicy{TimeoutSeconds: 600}
	effective, err := effectiveDevelopmentPolicy(local, "automatic")
	if err != nil || !reflect.DeepEqual(effective.Implementation.Providers, opus) || !reflect.DeepEqual(effective.Care.Providers, opus) {
		t.Fatalf("implementation=%+v care=%+v %v", effective.Implementation.Providers, effective.Care.Providers, err)
	}
	if order := (controlroot.CarePolicy{}).ProviderOrder(); !reflect.DeepEqual(order, opus) {
		t.Fatalf("care order without configuration = %+v", order)
	}
}

func TestOmittedLocalExecutionKeysUseDefaults(t *testing.T) {
	root := t.TempDir()
	if _, err := controlroot.Write(root, controlroot.Default("https://rails.example", 144, "acme/widget")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte("# machine settings\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	effective, err := effectiveDevelopmentPolicy(loaded, "automatic")
	if err != nil || !reflect.DeepEqual(effective.Implementation.Providers, []controlroot.ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}) || effective.Implementation.TimeoutSeconds != 900 || effective.Care.Skill != "builtin:babysit-pr" || effective.Care.TimeoutSeconds != 900 {
		t.Fatalf("omitted keys lost defaults: %+v %+v %v", effective.Implementation, effective.Care, err)
	}
}
