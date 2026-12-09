# Durable task bookkeeping outside worker reports. These records describe work
# and attempts; they never restore a workspace or agent session.
module Tasks
  # An administrator asks the worker to consider every task again from current
  # GitHub facts, without resetting a running attempt.
  def self.request_fresh!(project:, actor:)
    raise ActiveRecord::RecordNotFound unless project.organization.memberships.exists?(user: actor, role: "admin")
    project.with_lock do
      raise ActiveRecord::RecordNotFound, "Project has no repository binding" unless project.repository_binding
      project.tasks.find_each do |task|
        running = task.status == "running"
        task.update!(request_id: SecureRandom.uuid, status: running ? "running" : "deferred", next_check_at: nil,
          retry_count: running ? task.retry_count : 0, summary: "Operator requested a fresh task")
      end
    end
    project
  end

  def self.interrupt_run!(project:, run_id:, at: Time.current)
    TaskAttempt.joins(:task).where(tasks: { project_id: project.id }, run_id: run_id, status: "running").find_each do |attempt|
      interrupt_attempt!(attempt, "Execution run stopped before its final report", at)
    end
  end

  ABANDONED_SUMMARY = "Attempt had no live execution when its run started other work; interrupted".freeze

  # Ends every running task the current run is not executing: attempts left by
  # an earlier run, and attempts of this run whose final report never arrived.
  # The caller holds the project lock and has established that none is live.
  def self.interrupt_abandoned!(project:, at: Time.current)
    project.tasks.where(status: "running").find_each do |task|
      task.task_attempts.where(status: "running").order(:number).each { |attempt| interrupt_attempt!(attempt, ABANDONED_SUMMARY, at) }
      next unless task.reload.status == "running"
      task.update!(status: "interrupted", summary: ABANDONED_SUMMARY, next_check_at: nil, failure_code: nil)
    end
  end

  def self.interrupt_attempt!(attempt, summary, at)
    task = attempt.task
    publication = task.publication
    status = publication&.state == "published" && publication.pull_request_number.present? ? "completed" : "interrupted"
    if status == "completed"
      summary = "Published implementation: https://github.com/#{task.repository_binding.normalized_full_name}/pull/#{publication.pull_request_number}; handed off to PR care"
    end
    # An attempt cut off before its final report may have done work; it counts.
    attempt.update!(status: status, summary: summary, finished_at: at, recheck_wait: nil)
    task.update!(status: status, summary: summary, next_check_at: nil, failure_code: nil) if task.attempt_count == attempt.number
  end
  private_class_method :interrupt_attempt!
end
