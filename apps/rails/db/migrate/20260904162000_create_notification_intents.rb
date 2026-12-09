class CreateNotificationIntents < ActiveRecord::Migration[8.1]
  def change
    add_index :discord_notification_targets,
      [ :organization_id, :id ],
      unique: true,
      name: "index_discord_notification_targets_on_org_id"

    create_table :notification_intents do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :project, null: false, foreign_key: true
      t.references :discord_notification_target, null: false, foreign_key: true
      t.references :initiated_by, null: false, foreign_key: { to_table: :users }
      t.string :public_id, null: false
      t.string :kind, null: false
      t.string :state, null: false
      t.string :destination_channel_id, null: false
      t.string :content_digest, null: false
      t.datetime :delivery_attempted_at, null: false
      t.datetime :completed_at
      t.string :provider_message_id
      t.string :failure_code
      t.timestamps
    end

    add_index :notification_intents, :public_id, unique: true
    add_index :notification_intents, [ :organization_id, :project_id, :created_at ]
    add_foreign_key :notification_intents,
      :projects,
      column: [ :organization_id, :project_id ],
      primary_key: [ :organization_id, :id ],
      name: "notification_intents_project_organization_fk"
    add_foreign_key :notification_intents,
      :discord_notification_targets,
      column: [ :organization_id, :discord_notification_target_id ],
      primary_key: [ :organization_id, :id ],
      name: "notification_intents_target_organization_fk"
    add_check_constraint :notification_intents,
      "kind = 'test'",
      name: "notification_intents_kind"
    add_check_constraint :notification_intents,
      "state IN ('pending', 'delivered', 'failed')",
      name: "notification_intents_state"
    add_check_constraint :notification_intents,
      <<~SQL.squish,
        (state = 'pending' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NULL)
        OR (state = 'delivered' AND completed_at IS NOT NULL AND provider_message_id IS NOT NULL AND failure_code IS NULL)
        OR (state = 'failed' AND completed_at IS NOT NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL)
      SQL
      name: "notification_intents_terminal_result"
  end
end
