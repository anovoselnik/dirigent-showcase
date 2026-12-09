class RecordNotificationDeliveryIdentity < ActiveRecord::Migration[8.1]
  def change
    add_column :notification_intents, :destination_thread_id, :string
    add_check_constraint :notification_intents,
      "destination_thread_id IS NULL OR char_length(destination_thread_id) BETWEEN 1 AND 100",
      name: "notification_intents_destination_thread_bounds"
    add_check_constraint :notification_intents,
      "provider_thread_id IS NULL OR char_length(provider_thread_id) BETWEEN 1 AND 100",
      name: "notification_intents_provider_thread_bounds"
    add_check_constraint :notification_intents,
      "provider_nonce IS NULL OR char_length(provider_nonce) BETWEEN 1 AND 25",
      name: "notification_intents_provider_nonce_bounds"
  end
end
