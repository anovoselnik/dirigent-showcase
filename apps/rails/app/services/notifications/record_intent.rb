module Notifications
  # One durable intent exists per notification identity before any delivery.
  class RecordIntent
    def self.call(task:, identity:, payload:, content:, target:, thread: nil)
      intent = NotificationIntent.find_by(identity) || create(task:, identity:, payload:, content:, target:, thread:)
      DeliverNotificationIntentJob.perform_later(intent.public_id) if intent.pending?
      intent
    end

    # A savepoint keeps a concurrent duplicate from aborting the task report.
    def self.create(task:, identity:, payload:, content:, target:, thread:)
      NotificationIntent.transaction(requires_new: true) do
        NotificationIntent.create!(**identity, organization: task.project.organization, task: task,
          discord_notification_target: target, destination_channel_id: thread&.thread_channel_id || target&.channel_id,
          destination_thread_id: thread&.thread_channel_id, state: target ? "pending" : "failed",
          provider_nonce: SecureRandom.hex(12), message_payload: payload, content_digest: Digest::SHA256.hexdigest(content),
          failure_code: target ? nil : "missing_target", completed_at: target ? nil : Time.current)
      end
    rescue ActiveRecord::RecordNotUnique
      NotificationIntent.find_by!(identity)
    end
    private_class_method :create
  end
end
