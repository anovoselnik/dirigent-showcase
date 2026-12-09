package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

var probeLocalCodex = agenthost.ProbeCodex
var probeLocalClaude = agenthost.ProbeClaude

// Setup and doctor probe exactly the providers this project can run, once per
// distinct provider and model.
func configuredProviders(p controlroot.Policy) []controlroot.ProviderPolicy {
	var order []controlroot.ProviderPolicy
	if p.Implementation.Enabled {
		order = append(order, p.Implementation.Providers...)
	}
	if p.Care.Mode == "maintenance" {
		order = append(order, p.Care.ProviderOrder()...)
		order = append(order, p.Care.ReviewProviderOrder()...)
	}
	var distinct []controlroot.ProviderPolicy
	for _, provider := range order {
		if !slices.Contains(distinct, provider) {
			distinct = append(distinct, provider)
		}
	}
	return distinct
}

// checkProviderEnvironment resolves each configured provider as a turn in root
// would, prints its path and version, and probes its sign-in.
func checkProviderEnvironment(ctx context.Context, root string, p controlroot.Policy, output io.Writer) error {
	for _, provider := range configuredProviders(p) {
		model := ""
		if provider.Model != "" {
			model = " (model " + provider.Model + ")"
		}
		fmt.Fprintf(output, "Checking the developer environment for %s...\n", providerLabel(provider.Name))
		installation, err := resolveProvider(ctx, root, provider.Name)
		if err != nil {
			return err
		}
		fmt.Fprintf(output, "%s: %s (%s)\n", providerLabel(provider.Name), installation.Path, installation.Version)
		fmt.Fprintf(output, "Checking %s%s authentication and execution...\n", providerLabel(provider.Name), model)
		host, err := localProvider(provider.Name, provider.Model, 0, nil)
		if err != nil {
			return err
		}
		switch host := host.(type) {
		case agenthost.Codex:
			err = probeLocalCodex(ctx, host)
		case agenthost.Claude:
			err = probeLocalClaude(ctx, host)
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(output, "%s%s authentication and execution verified; provider output withheld.\n", providerLabel(provider.Name), model)
	}
	return nil
}

// reportExecutionSources prints where each effective execution setting came
// from, and the project's commands. Setting values are withheld.
func reportExecutionSources(output io.Writer, p controlroot.Policy) {
	inherited := map[string]string{"care.providers": "implementation.providers", "care.timeout_seconds": "implementation.timeout_seconds"}
	fmt.Fprintln(output, "Execution setting sources (values withheld):")
	for _, key := range controlroot.ExecutionSettings {
		source := p.Source(key)
		if parent := inherited[key]; source == controlroot.SourceSession && parent != "" {
			source += " (inherits " + parent + ")"
		}
		if key == "care.review_providers" && source == controlroot.SourceDefault {
			source += " (inherits care.providers)"
		}
		used := true
		switch {
		case strings.HasPrefix(key, "implementation."):
			used = p.Implementation.Enabled
		case strings.HasPrefix(key, "care."):
			used = p.Care.Mode == "maintenance"
		}
		if !used {
			source += "; unused in " + p.DevelopmentMode + " development"
		}
		fmt.Fprintf(output, "  %s: %s\n", key, source)
	}
	reportProjectCommands(output, p)
}

// reportProjectCommands names the commands from .dirigent/config.toml.
func reportProjectCommands(output io.Writer, p controlroot.Policy) {
	setup, verify := p.Setup, p.Verify
	if setup == "" {
		setup = "none"
	}
	if verify == "" {
		verify = "none; CI checks gate published changes"
	}
	fmt.Fprintf(output, "Setup command (each fresh execution workspace): %s\nVerify command (before publication): %s\n", setup, verify)
}
