module WorkerContract
  module V1
    module TaskRecord
      def self.recent(project)
        TaskAttempt.joins(:task).where(tasks: { project_id: project.id }).includes(task: [ :resource_monitor, :task_attempts, { project: :execution_session, publication: :repository_binding } ])
          .order(updated_at: :desc).limit(20).map { |attempt| serialize(attempt) }
      end

      def self.serialize(attempt)
        task = attempt.task
        monitor = task.resource_monitor
        current = task.attempt_count == attempt.number
        { task_id: task.public_id, attempt_id: attempt.public_id,
          run_id: attempt.run_id, attempt_number: attempt.number, status: attempt.status,
          task_status: current ? task.status : attempt.status,
          resource_kind: monitor.resource_kind, resource_number: monitor.resource_number,
          retry_count: task.retry_count, retry_limit: task.retry_limit,
          summary: current ? task.summary : attempt.summary, failure_code: current ? task.failure_code : attempt.failure_code,
          next_check_at: current ? task.next_check_at&.iso8601(6) : nil,
          stage: current ? Tasks::Status.call(task).stage : nil,
          pull_request_url: task.linked_publication&.url }.compact
      end
    end
  end
end
