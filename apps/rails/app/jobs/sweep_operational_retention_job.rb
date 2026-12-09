class SweepOperationalRetentionJob < ApplicationJob
  queue_as :default

  def perform(at: Time.current)
    Operations::Retention.sweep(at: at)
  end
end
