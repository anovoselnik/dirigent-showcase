module Notifications
  class DeliverTest
    Result = Data.define(:intent, :error_code)

    def self.call(actor:, project:, client: Discord.client, clock: -> { Time.current })
      target = project.discord_notification_target
      raise Discord::PermissionDenied, "discord_target_not_configured" unless target

      connection = project.organization.discord_connection
      content = "Dirigent test notification for #{project.repository_binding.full_name}."
      intent = NotificationIntent.create!(
        organization: project.organization,
        project: project,
        discord_notification_target: target,
        initiated_by: actor,
        kind: "test",
        state: "pending",
        destination_channel_id: target.channel_id,
        content_digest: Digest::SHA256.hexdigest(content),
        delivery_attempted_at: clock.call
      )

      Discord::ConnectionAccess.call(connection: connection)
      message = client.send_message(channel_id: target.channel_id, content: content)
      intent.update!(
        state: "delivered",
        provider_message_id: message.id,
        completed_at: clock.call
      )
      Result.new(intent: intent, error_code: nil)
    rescue Discord::Error => error
      failure_code = Discord.delivery_failure(error).code
      intent&.update!(state: "failed", failure_code: failure_code, completed_at: clock.call)
      Result.new(intent: intent, error_code: failure_code)
    end
  end
end
