require "uri"

module Notifications
  # The worker decides readiness and task outcomes. Rails validates the reported
  # identity and delivers the existing deduplicated notifications; it does not
  # schedule care or evaluate the workflow again.
  class RecordTaskOutcome
    def self.call(task:)
      return if task.status == "running"

      merge_ready(task) || terminal_failure(task)
    end

    def self.merge_ready(task)
      readiness = task.outcome["merge_readiness"]
      return unless readiness&.fetch("decision") == "ready"

      monitor = task.resource_monitor.reload
      pull_request = readiness.fetch("pull_request")
      validate_readiness!(task:, monitor:, readiness:, pull_request:)
      # A hint recorded after the attempt observed GitHub may have changed the
      # head, checks, or reviews. Its fresh attempt decides readiness again.
      return unless task.merge_ready?

      target = task.project.discord_notification_target
      thread = target && task.project.discord_pull_request_threads.find_by(pull_request_number: monitor.resource_number)
      identity = { project: task.project, kind: "merge_ready", resource_kind: "pull_request", resource_number: monitor.resource_number,
        head_sha: readiness.fetch("head_sha"), workflow_fingerprint: readiness.fetch("workflow_fingerprint"),
        evidence_version: readiness.fetch("evidence_version") }
      RecordIntent.call(task: task, identity: identity, payload: readiness.deep_dup, content: Message.merge_ready(readiness),
        target: target, thread: thread)
    end

    # A failure that stops automatic work needs the operator once per head and
    # failure. A failed care repair remains a needs-input handoff until its
    # execution budget is spent; waiting and not-ready outcomes never notify.
    def self.terminal_failure(task)
      return unless task.status == "blocked" && task.failure_code.present? && task.failure_code != "operator_cancelled"
      exhausted = task.retry_count >= task.retry_limit
      return if task.failure_code == "verification_failed" && !exhausted

      monitor = task.resource_monitor
      repository = task.repository_binding.normalized_full_name
      path = monitor.resource_kind == "issue" ? "issues" : "pull"
      payload = { "repository" => repository, "resource_kind" => monitor.resource_kind, "resource_number" => monitor.resource_number,
        "url" => "https://github.com/#{repository}/#{path}/#{monitor.resource_number}", "result" => "terminal_failure",
        "summary" => task.summary.to_s.first(500), "action" => "Inspect the task in Dirigent, correct the cause, and request the task again" }
      WorkerContract::StructuredContent.validate!(payload)
      head = task.observed_head.to_s.match?(/\A[0-9a-f]{40,64}\z/) ? task.observed_head : Digest::SHA256.hexdigest("task:#{task.public_id}")
      identity = { project: task.project, kind: "terminal_failure", resource_kind: monitor.resource_kind, resource_number: monitor.resource_number,
        head_sha: head, workflow_fingerprint: Digest::SHA256.hexdigest([ task.failure_code, (task.attempt_count if exhausted) ].to_json), evidence_version: "task-v1" }
      RecordIntent.call(task: task, identity: identity, payload: payload, content: Message.handoff(payload),
        target: task.project.discord_notification_target)
    end

    def self.validate_readiness!(task:, monitor:, readiness:, pull_request:)
      unless monitor.resource_kind == "pull_request" && monitor.resource_number == pull_request.fetch("number") &&
          task.observed_head == readiness.fetch("head_sha")
        raise WorkerContract::InvalidRequest, "Readiness must identify the task and its observed head"
      end

      uri = URI.parse(pull_request.fetch("url"))
      expected_path = "/#{task.repository_binding.normalized_full_name}/pull/#{monitor.resource_number}"
      unless uri.scheme == "https" && uri.host == "github.com" && uri.path.downcase == expected_path
        raise WorkerContract::InvalidRequest, "Readiness URL does not identify the task pull request"
      end
    rescue URI::InvalidURIError
      raise WorkerContract::InvalidRequest, "Readiness URL is invalid"
    end
    private_class_method :merge_ready, :terminal_failure, :validate_readiness!
  end
end
