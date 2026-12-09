class CreateWorkerCredentials < ActiveRecord::Migration[8.1]
  def change
    create_table :worker_credentials do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :project, null: false, foreign_key: true
      t.references :created_by, null: false, foreign_key: { to_table: :users }
      t.references :revoked_by, foreign_key: { to_table: :users }
      t.references :rotated_from, foreign_key: { to_table: :worker_credentials }
      t.string :version, null: false, default: "v1"
      t.string :prefix, null: false
      t.string :token_digest, null: false
      t.jsonb :scopes, null: false, default: []
      t.datetime :expires_at, null: false
      t.datetime :revoked_at
      t.datetime :last_used_at
      t.integer :lock_version, null: false, default: 0
      t.timestamps
    end

    add_index :worker_credentials, :prefix, unique: true
    add_index :worker_credentials, :token_digest, unique: true
    add_index :worker_credentials, [ :organization_id, :project_id, :id ], unique: true,
      name: "index_worker_credentials_on_org_project_id"
    add_index :worker_credentials, [ :project_id, :expires_at ],
      where: "revoked_at IS NULL",
      name: "index_usable_worker_credentials"
    add_foreign_key :worker_credentials,
      :projects,
      column: [ :organization_id, :project_id ],
      primary_key: [ :organization_id, :id ],
      name: "worker_credentials_project_organization_fk"
    add_check_constraint :worker_credentials,
      "version = 'v1'",
      name: "worker_credentials_version"
    add_check_constraint :worker_credentials,
      "jsonb_typeof(scopes) = 'array'",
      name: "worker_credentials_scopes_array"
    add_check_constraint :worker_credentials,
      "expires_at > created_at",
      name: "worker_credentials_positive_lifetime"
    add_check_constraint :worker_credentials,
      "(revoked_at IS NULL AND revoked_by_id IS NULL) OR (revoked_at IS NOT NULL AND revoked_by_id IS NOT NULL)",
      name: "worker_credentials_revocation_audit"
  end
end
