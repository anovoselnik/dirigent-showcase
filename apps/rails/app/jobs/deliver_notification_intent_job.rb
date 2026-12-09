class DeliverNotificationIntentJob < ApplicationJob
  queue_as :default

  def perform(public_id)
    intent = NotificationIntent.find_by(public_id: public_id, kind: NotificationIntent::WORKFLOW_KINDS)
    Notifications::DeliverOutcome.call(intent:) if intent
  end
end
