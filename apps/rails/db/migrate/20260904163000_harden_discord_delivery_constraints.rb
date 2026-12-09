class HardenDiscordDeliveryConstraints < ActiveRecord::Migration[8.1]
  def change
    add_check_constraint :discord_connections,
      "char_length(account_id) BETWEEN 1 AND 100 AND char_length(account_username) BETWEEN 1 AND 100",
      name: "discord_connections_account_bounds"
    add_check_constraint :discord_notification_targets,
      "char_length(guild_name) BETWEEN 1 AND 100 AND char_length(channel_name) BETWEEN 1 AND 100 AND char_length(connected_account_id) BETWEEN 1 AND 100",
      name: "discord_targets_display_bounds"
    add_check_constraint :notification_intents,
      "failure_code IS NULL OR failure_code IN ('reconnect_required', 'missing_bot', 'missing_permission', 'rate_limited', 'temporary_failure')",
      name: "notification_intents_failure_code"
    add_check_constraint :notification_intents,
      "char_length(destination_channel_id) BETWEEN 1 AND 100 AND char_length(content_digest) = 64",
      name: "notification_intents_identity_bounds"
    add_check_constraint :notification_intents,
      "provider_message_id IS NULL OR char_length(provider_message_id) BETWEEN 1 AND 100",
      name: "notification_intents_provider_message_bounds"
  end
end
