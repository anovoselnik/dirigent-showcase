package reconcile

import (
	"fmt"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// mergeImplementationDescription keeps the original reviewer context stable
// while incorporating material changes reported by later verification repairs.
func mergeImplementationDescription(current, update agenthost.ImplementationDescription) agenthost.ImplementationDescription {
	merged := update
	merged.Title = current.Title
	merged.Why = current.Why
	merged.Changes = mergeDescriptionItems(current.Changes, update.Changes, 5)
	merged.ReviewerNotes = mergeDescriptionItems(current.ReviewerNotes, update.ReviewerNotes, 3)
	return merged
}

func renderImplementationDescription(description agenthost.ImplementationDescription, verification []workerapi.Evidence) string {
	var body strings.Builder
	fmt.Fprintf(&body, "## Why\n\n%s\n\n## What changed\n", strings.TrimSpace(description.Why))
	for _, change := range description.Changes {
		fmt.Fprintf(&body, "\n- %s", strings.TrimSpace(change))
	}
	body.WriteString("\n\n## Verification\n")
	if len(verification) == 0 {
		body.WriteString("\n- Not run locally: the repository configures no verify command, so CI checks gate this change.")
	}
	for _, evidence := range verification {
		reference := strings.TrimSpace(evidence.Reference)
		if reference == "" {
			fmt.Fprintf(&body, "\n- %s", evidence.Summary)
			continue
		}
		fmt.Fprintf(&body, "\n- %s — %s", markdownCode(reference), evidence.Result)
	}
	if len(description.ReviewerNotes) > 0 {
		body.WriteString("\n\n## Reviewer notes\n")
		for _, note := range description.ReviewerNotes {
			fmt.Fprintf(&body, "\n- %s", strings.TrimSpace(note))
		}
	}
	return body.String()
}

func mergeDescriptionItems(current, update []string, limit int) []string {
	current = uniqueDescriptionItems(current)
	novel := []string{}
	seen := map[string]bool{}
	for _, item := range current {
		seen[item] = true
	}
	for _, item := range uniqueDescriptionItems(update) {
		if !seen[item] {
			novel = append(novel, item)
		}
	}
	if len(current)+len(novel) <= limit {
		return append(current, novel...)
	}
	updateSlots := min(len(novel), max(1, limit/2))
	currentSlots := min(len(current), limit-updateSlots)
	updateSlots = min(len(novel), limit-currentSlots)
	merged := append([]string{}, current[:currentSlots]...)
	return append(merged, novel[:updateSlots]...)
}

func uniqueDescriptionItems(groups ...[]string) []string {
	seen := map[string]bool{}
	var items []string
	for _, group := range groups {
		for _, item := range group {
			item = strings.TrimSpace(item)
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			items = append(items, item)
		}
	}
	return items
}

// verificationReference names the configured command on one bounded line.
func verificationReference(command string) string {
	return boundedText(strings.Join(strings.Fields(command), " "), 255)
}

func markdownCode(value string) string {
	if strings.Contains(value, "`") {
		return "`` " + value + " ``"
	}
	return "`" + value + "`"
}
