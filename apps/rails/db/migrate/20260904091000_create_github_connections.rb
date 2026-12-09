class CreateGithubConnections < ActiveRecord::Migration[8.1]
  def change
    create_table :github_connections do |t|
      t.references :organization, null: false, foreign_key: true, index: { unique: true }
      t.references :connected_by, null: false, foreign_key: { to_table: :users }
      t.references :revoked_by, foreign_key: { to_table: :users }
      t.string :account_id, null: false
      t.string :account_login, null: false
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

    add_check_constraint :github_connections,
      "jsonb_typeof(scopes) = 'array'",
      name: "github_connections_scopes_array"
  end
end
