module Tasks
  # Display-only projection of durable worker task reports, shared by the
  # browser and the command center. It never grants work; readiness comes only
  # from the worker's report while no newer repository hint supersedes it.
  module Status
    LABELS = {
      "implementing" => "Implementing", "fixing_ci" => "Fixing CI", "rebasing" => "Rebasing",
      "reviewing" => "Reviewing", "repairing" => "Repairing", "verifying" => "Verifying", "publishing" => "Publishing",
      "cleaning_up" => "Cleaning issue scratch", "fresh_retry" => "Fresh issue retry on start",
      "observing" => "Observing", "recovering" => "Recovering; status unconfirmed",
      "needs_input" => "Needs your input", "waiting_for_review" => "Waiting for review",
      "waiting_for_ci" => "Waiting for CI", "waiting" => "Waiting", "failed" => "Failed",
      "verification_failed" => "Verification failed", "completed" => "Completed",
      "ready_for_merge" => "Ready for human merge", "abandoned" => "Abandoned by operator"
    }.freeze
    ATTENTION_STAGES = %w[needs_input failed verification_failed].freeze

    Result = Data.define(:stage, :readiness, :rechecking, :waiting_reason, :last_error, :action, :next_retry_at) do
      def label = LABELS.fetch(stage)
      def attention? = ATTENTION_STAGES.include?(stage)
    end

    def self.call(task, worker: task.project.execution_session)
      outcome = task.outcome || {}
      stage = stage(task, outcome, worker)
      Result.new(stage: stage, readiness: readiness(task, stage), rechecking: task.readiness_reported? && stage != "ready_for_merge",
        waiting_reason: (task.summary if task.status == "deferred" && task.failure_code.blank? && stage != "ready_for_merge"),
        last_error: ("#{task.failure_code.humanize}: #{task.summary}" if task.failure_code.present? && task.failure_code != "operator_cancelled"),
        action: outcome.dig("handoff", "unresolved_action").presence, next_retry_at: task.next_check_at)
    end

    # Aggregates use the same durable facts as the per-task projection.
    def self.counts(scope)
      ready = scope.merge_ready.count
      { active: scope.where(status: "running").count, waiting: scope.where(status: %w[deferred interrupted]).count - ready,
        attention: attention(scope).count, ready: ready }
    end

    # Blocked tasks, except deliberate abandonment, need the operator's decision.
    def self.attention(scope)
      scope.where(status: "blocked").where("tasks.failure_code IS DISTINCT FROM 'operator_cancelled'")
    end

    def self.stage(task, outcome, worker)
      issue = task.resource_monitor.resource_kind == "issue"
      case task.status
      when "running"
        return "recovering" unless worker&.connectivity_state == "connected" && worker.current_execution?
        attempt = task.task_attempts.max_by(&:number)
        worker.lifecycle_tasks.find { |entry| entry["attempt_id"] == attempt&.public_id }&.fetch("stage", nil).presence_in(LABELS.keys) ||
          (issue ? "implementing" : "observing")
      when "interrupted" then issue ? "fresh_retry" : "recovering"
      when "blocked"
        return "abandoned" if task.failure_code == "operator_cancelled"
        failed_test = Array(outcome["evidence"]).any? { |item| item["kind"] == "test" && item["result"] == "failed" }
        return "verification_failed" if task.failure_code == "verification_failed" || failed_test
        task.failure_code.blank? || outcome.dig("handoff", "unresolved_action").present? ? "needs_input" : "failed"
      when "deferred"
        return "ready_for_merge" if task.merge_ready?
        outcome.dig("pull_request_observation", "checks", "pending").to_i.positive? ? "waiting_for_ci" : "waiting"
      else "completed"
      end
    end

    def self.readiness(task, stage)
      return unless task.resource_monitor.resource_kind == "pull_request" && task.status != "completed" && stage != "abandoned"
      return "ready" if stage == "ready_for_merge"
      return "blocked" if ATTENTION_STAGES.include?(stage)
      "waiting" unless task.status == "running"
    end
    private_class_method :stage, :readiness
  end
end
