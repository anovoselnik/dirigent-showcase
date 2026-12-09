class SweepNotificationIntentsJob < ApplicationJob
  queue_as :default

  BATCH_SIZE = 100

  def perform(at: Time.current)
    NotificationIntent.where(kind: NotificationIntent::WORKFLOW_KINDS, state: "delivering")
      .where(delivery_attempted_at: ..(at - Notifications::DeliverOutcome::STALE_DELIVERY_AFTER))
      .find_each do |intent|
        intent.with_lock do
          next unless intent.state == "delivering" &&
            intent.delivery_attempted_at <= at - Notifications::DeliverOutcome::STALE_DELIVERY_AFTER

          within_nonce_window = intent.delivery_attempted_at >=
            at - Notifications::DeliverOutcome::NONCE_RECOVERY_WINDOW
          retry_at = at if intent.attempt_count < NotificationIntent.delivery_attempt_limit &&
            within_nonce_window
          intent.update!(
            state: "ambiguous",
            failure_code: "ambiguous_result",
            run_after: retry_at
          )
        end
      end

    NotificationIntent.where(kind: NotificationIntent::WORKFLOW_KINDS)
      .where("state = 'pending' OR (state IN ('retrying', 'ambiguous') AND run_after <= ?)", at)
      .order(:id)
      .limit(BATCH_SIZE)
      .pluck(:public_id)
      .each { |public_id| DeliverNotificationIntentJob.perform_later(public_id) }
  end
end
