module WorkerContract
  module V1
    class Heartbeat
      def self.record!(session:, attributes:)
        session.project.with_lock { record_locked!(session: session.reload, attributes: attributes) }
      end

      def self.record_locked!(session:, attributes:)
        session.require_current_execution!
        raise IncompatibleSession unless session.development_policy_current?
        accepted_at = Time.current
        tasks = attributes.fetch(:lifecycle_tasks, [])
        active_ids = TaskAttempt.where(run_id: session.run_id, public_id: tasks.map { |task| task["attempt_id"] }, status: "running").pluck(:public_id).to_set
        session.update!(
          health_state: attributes.fetch(:health_state),
          execution_blocker: attributes[:execution_blocker],
          lifecycle_tasks: tasks.select { |task| active_ids.include?(task["attempt_id"]) },
          last_seen_at: accepted_at
        )

        response = {
          session_id: session.public_id,
          accepted_at: accepted_at.iso8601(6)
        }
        response[:coordinator_status] = coordinator_status(session.project.repository_binding) if session.project.repository_binding
        response
      end

      def self.coordinator_status(repository_binding)
        health = RepositoryMonitoring::Status.health(repository_binding)
        {
          task_records: TaskRecord.recent(repository_binding.project),
          connectivity: "connected",
          webhook_delivery: repository_binding.webhook_health,
          repository_monitoring: health.fetch(:state),
          detail: health.fetch(:detail),
          dependencies: Dependencies::Graph.status(repository_binding.project).presence,
          observation: RepositoryMonitoring::Status.call(repository_binding)
        }.compact
      end
    end
  end
end
