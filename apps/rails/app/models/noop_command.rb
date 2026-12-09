class NoopCommand < ApplicationRecord
  belongs_to :organization_status

  scope :pending, -> { where(state: "pending") }

  def self.schedule!(organization_status:)
    transaction do
      command = create!(organization_status: organization_status)
      NoopCommandJob.perform_later(command.id)
      command
    end
  end

  def completed?
    state == "completed"
  end

  def execute!
    with_lock do
      return if completed?

      organization_status.update!(state: "ready", detail: "No-op command completed")
      update!(state: "completed", executions_count: 1, completed_at: Time.current)
    end
  end
end
