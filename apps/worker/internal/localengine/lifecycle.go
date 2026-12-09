package localengine

// LifecycleStage projects typed controller activity, never agent output.
func (t TaskState) LifecycleStage() string {
	if t.StageName == "cleanup" && t.Active() {
		return "cleaning_up"
	}
	// Durable Rails projections name settled readiness and operator decisions.
	if (t.StageName == "ready_for_merge" || t.StageName == "abandoned") && !t.Active() {
		return t.StageName
	}
	if t.ResourceKind == "issue" && (t.State == "suspended" || t.State == "interrupted") {
		return "fresh_retry"
	}
	if t.State == "suspended" || t.State == "interrupted" {
		return "recovering"
	}
	if t.StageName == "verification_failed" {
		return "verification_failed"
	}
	if t.StageName == "needs_input" {
		return "needs_input"
	}
	if t.State == "waiting" && t.StageName == "waiting_for_review" {
		return "waiting_for_review"
	}
	if t.State == "waiting" {
		if t.StageName == "waiting_for_ci" {
			return "waiting_for_ci"
		}
		return "waiting"
	}
	if t.State == "failed" {
		return "failed"
	}
	if t.State == "completed" && t.StageName != "waiting_for_review" {
		return "completed"
	}
	switch t.StageName {
	case "implement", "implementation", "agent":
		return "implementing"
	case "fixing_ci", "rebasing", "reviewing", "repairing", "waiting_for_review", "waiting_for_ci", "needs_input", "failed":
		return t.StageName
	case "responding_to_feedback":
		// Replies to findings and feedback belong to a repair pass.
		return "repairing"
	case "verify", "verification", "final_revalidation", "verifying":
		return "verifying"
	case "publish", "publication", "effect", "publishing":
		return "publishing"
	}
	if t.Active() && t.ResourceKind == "issue" {
		return "implementing"
	}
	return "observing"
}

func (t TaskState) LifecycleLabel() string {
	switch t.LifecycleStage() {
	case "waiting":
		return "Waiting"
	case "failed":
		return "Failed"
	case "verification_failed":
		return "Verification failed"
	case "completed":
		return "Completed"
	case "implementing":
		return "Implementing"
	case "fixing_ci":
		return "Fixing CI"
	case "rebasing":
		return "Rebasing"
	case "reviewing":
		return "Reviewing"
	case "repairing":
		return "Repairing"
	case "verifying":
		return "Verifying"
	case "publishing":
		return "Publishing"
	case "cleaning_up":
		return "Cleaning issue scratch"
	case "fresh_retry":
		return "Fresh issue retry on start"
	case "recovering":
		return "Recovering; status unconfirmed"
	case "needs_input":
		return "Needs your input"
	case "waiting_for_review":
		return "Waiting for review"
	case "waiting_for_ci":
		return "Waiting for CI"
	case "ready_for_merge":
		return "Ready for human merge"
	case "abandoned":
		return "Abandoned by operator"
	default:
		return "Observing"
	}
}

func ExecutionBlockerLabel(code string) string {
	switch code {
	case "none":
		return "Prerequisites available; authority and current head checked before each effect"
	case "paused":
		return "Paused; resume the worker to claim new work"
	case "care_skill_missing":
		return "Care skill unavailable; restore the configured trusted skill binding"
	case "maintenance_evidence_missing":
		return "Maintenance evidence missing; complete the documented explicit-adoption validation"
	case "execution_unavailable":
		return "Executor unavailable; run dirigent doctor locally and restart"
	default:
		return "Not yet reported; connect an updated worker"
	}
}

func DevelopmentLabel(mode string) string {
	switch mode {
	case "automatic":
		return "Automatic: implement and publish eligible issues; maintain watched same-repository PRs after authority and prerequisite checks"
	case "supervised":
		return "Supervised: confirm publication locally; ask an administrator to select Automatic development for automatic PR maintenance"
	case "observation_only":
		return "Observation only: publication and maintenance disabled; an administrator can change Development mode in project settings"
	default:
		return "Unsupported development mode; update the worker and rerun setup"
	}
}
