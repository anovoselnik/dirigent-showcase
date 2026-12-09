class NoopCommandJob < ApplicationJob
  queue_as :default

  def perform(noop_command_id)
    NoopCommand.find(noop_command_id).execute!
  end
end
