class SweepDueNoopCommandsJob < ApplicationJob
  queue_as :default

  def perform
    NoopCommand.pending.order(:id).limit(100).pluck(:id).each do |noop_command_id|
      NoopCommandJob.perform_later(noop_command_id)
    end
  end
end
