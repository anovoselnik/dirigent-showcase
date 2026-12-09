module RepositoryMonitoring
  class Status
    def self.health(binding, at: Time.current)
      session = binding.project.execution_session
      { state: session&.current_execution? ? "healthy" : "pending", detail: "Worker owns repository observation and retry scheduling" }
    end

    def self.call(binding)
      tasks = binding.project.tasks.joins(:resource_monitor).where(resource_monitors: { resource_kind: "pull_request" })
      {
        last_webhook_at: binding.last_webhook_at&.iso8601(6),
        tracked_count: tasks.count,
        queued_count: binding.resource_monitors.where("event_cursor > consumed_event_cursor").count,
        active_count: tasks.where(status: "running").count,
        waiting_count: tasks.where(status: "deferred").count,
        **CurrentWork.new(binding).counts,
        excluded_authors: binding.project.selection_policy.fetch("excluded_authors"),
        excluded_labels: binding.project.selection_policy.fetch("excluded_labels")
      }
    end
  end
end
