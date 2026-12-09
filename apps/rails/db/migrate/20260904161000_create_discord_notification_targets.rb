class CreateDiscordNotificationTargets < ActiveRecord::Migration[8.1]
  def change
    add_index :discord_connections,
      [ :organization_id, :id ],
      unique: true,
      name: "index_discord_connections_on_org_id"

    create_table :discord_notification_targets do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :project, null: false, foreign_key: true, index: { unique: true }
      t.references :discord_connection, null: false, foreign_key: true
      t.string :guild_id, null: false
      t.string :guild_name, null: false
      t.string :channel_id, null: false
      t.string :channel_name, null: false
      t.string :connected_account_id, null: false
      t.timestamps
    end

    add_foreign_key :discord_notification_targets,
      :projects,
      column: [ :organization_id, :project_id ],
      primary_key: [ :organization_id, :id ],
      name: "discord_targets_project_organization_fk"
    add_foreign_key :discord_notification_targets,
      :discord_connections,
      column: [ :organization_id, :discord_connection_id ],
      primary_key: [ :organization_id, :id ],
      name: "discord_targets_connection_organization_fk"
    add_check_constraint :discord_notification_targets,
      "char_length(guild_id) BETWEEN 1 AND 100 AND char_length(channel_id) BETWEEN 1 AND 100",
      name: "discord_targets_provider_identifier_bounds"
  end
end
