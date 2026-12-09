class CreateDiscordConnections < ActiveRecord::Migration[8.1]
  def change
    create_table :discord_oauth_attempts do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :browser_session, null: false, foreign_key: true
      t.references :initiated_by, null: false, foreign_key: { to_table: :users }
      t.string :state_digest, null: false
      t.string :return_to, null: false
      t.datetime :expires_at, null: false
      t.datetime :consumed_at
      t.timestamps
    end
    add_index :discord_oauth_attempts, :state_digest, unique: true
    add_index :discord_oauth_attempts, [ :browser_session_id, :expires_at ]
    add_index :discord_oauth_attempts,
      [ :organization_id, :browser_session_id, :initiated_by_id ],
      name: "index_discord_oauth_attempts_on_tenant_session_actor"
    add_foreign_key :discord_oauth_attempts,
      :browser_sessions,
      column: [ :organization_id, :browser_session_id, :initiated_by_id ],
      primary_key: [ :organization_id, :id, :user_id ],
      name: "discord_oauth_attempts_session_organization_user_fk"
    add_check_constraint :discord_oauth_attempts,
      "expires_at > created_at",
      name: "discord_oauth_attempts_positive_lifetime"

    create_table :discord_connections do |t|
      t.references :organization, null: false, foreign_key: true, index: { unique: true }
      t.references :connected_by, null: false, foreign_key: { to_table: :users }
      t.references :revoked_by, foreign_key: { to_table: :users }
      t.string :account_id, null: false
      t.string :account_username, null: false
      t.text :access_token
      t.text :refresh_token
      t.jsonb :scopes, null: false, default: []
      t.datetime :access_token_expires_at
      t.datetime :refresh_token_expires_at
      t.datetime :revoked_at
      t.datetime :revocation_attempted_at
      t.datetime :provider_revoked_at
      t.string :revocation_error_code
      t.datetime :invalidated_at
      t.string :last_error_code
      t.integer :lock_version, null: false, default: 0
      t.timestamps
    end
    add_check_constraint :discord_connections,
      "jsonb_typeof(scopes) = 'array'",
      name: "discord_connections_scopes_array"
  end
end
