package main

import (
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

// Only execution prerequisites come from local policy.
// A local flag can neither grant publication nor suppress project revocation.
func effectiveDevelopmentPolicy(policy controlroot.Policy, mode string, central ...*workerv1.ProjectBranchUpdatePolicy) (controlroot.Policy, error) {
	policy, err := composeDevelopmentPolicy(policy, mode, central...)
	if err != nil {
		return policy, err
	}
	if err := policy.Validate(); err != nil {
		return policy, fmt.Errorf("project development mode %s requires local execution configuration: %w", mode, err)
	}
	return policy, nil
}

// composeDevelopmentPolicy applies the project mode without validating the
// result, so doctor can report sources and missing settings of a blocked policy.
func composeDevelopmentPolicy(policy controlroot.Policy, mode string, central ...*workerv1.ProjectBranchUpdatePolicy) (controlroot.Policy, error) {
	policy.DevelopmentMode = mode
	policy.Care.Mode = "disabled"
	policy.Care.AllowedPullRequests = nil
	policy.Care.Maintenance = controlroot.MaintenancePolicy{}
	policy.Care.BranchUpdate = controlroot.BranchUpdatePolicy{}
	if len(central) > 0 && central[0] != nil {
		p := central[0]
		policy.Care.BranchUpdate = controlroot.BranchUpdatePolicy{Strategy: string(p.Strategy), Conflicts: string(p.Conflicts), MaxAttempts: p.MaxAttempts, TimeoutSeconds: p.TimeoutSeconds, OwnedPullRequests: p.OwnedPullRequests}
	}
	switch mode {
	case "automatic", "supervised":
		// Execution defaults do not confer authority; the project mode above does.
		if len(policy.Implementation.Providers) == 0 {
			policy.Implementation.Providers = controlroot.DefaultProviders()
		}
		if policy.Implementation.TimeoutSeconds == 0 {
			policy.Implementation.TimeoutSeconds = 900
		}
		policy.Implementation.Enabled = true
		policy.Implementation.Automatic = mode == "automatic"
		if mode == "automatic" {
			policy.Care.Mode = "maintenance"
			policy.Care.Maintenance.AutomaticOwned = true
			if policy.Care.Skill == "" {
				policy.Care.Skill = "builtin:babysit-pr"
			}
			if policy.Care.TimeoutSeconds == 0 {
				policy.Care.TimeoutSeconds = min(policy.Implementation.TimeoutSeconds, controlroot.MaximumCareTimeoutSeconds)
				policy.SetSource("care.timeout_seconds", controlroot.SourceSession)
			}
			if len(policy.Care.Providers) == 0 {
				policy.Care.Providers = append([]controlroot.ProviderPolicy{}, policy.Implementation.Providers...)
				policy.SetSource("care.providers", controlroot.SourceSession)
			}
		}
	case "observation_only":
		policy.Implementation.Enabled = false
		policy.Implementation.Automatic = false
		policy.Care.Mode = "disabled"
	default:
		return policy, fmt.Errorf("unsupported project development mode; update the worker")
	}
	return policy, nil
}
