class CreateWorkerSessions < ActiveRecord::Migration[8.1]
  def change
    create_table :worker_sessions do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :project, null: false, foreign_key: true
      t.references :worker_credential, null: false, foreign_key: { on_delete: :restrict }
      t.string :public_id, null: false
      t.string :protocol_version, null: false
      t.string :client_name, null: false
      t.string :client_version, null: false
      t.jsonb :capabilities, null: false, default: []
      t.string :health_state
      t.integer :maximum_concurrency
      t.integer :available_concurrency
      t.datetime :last_seen_at, null: false
      t.timestamps
    end

    add_index :worker_sessions, :public_id, unique: true
    add_index :worker_sessions, [ :organization_id, :project_id, :id ], unique: true,
      name: "index_worker_sessions_on_org_project_id"
    add_index :worker_sessions, [ :project_id, :last_seen_at ]
    add_foreign_key :worker_sessions,
      :projects,
      column: [ :organization_id, :project_id ],
      primary_key: [ :organization_id, :id ],
      name: "worker_sessions_project_organization_fk"
    add_foreign_key :worker_sessions,
      :worker_credentials,
      column: [ :organization_id, :project_id, :worker_credential_id ],
      primary_key: [ :organization_id, :project_id, :id ],
      name: "worker_sessions_credential_project_fk"
    add_check_constraint :worker_sessions,
      "protocol_version = 'v1'",
      name: "worker_sessions_protocol_version"
    add_check_constraint :worker_sessions,
      "jsonb_typeof(capabilities) = 'array'",
      name: "worker_sessions_capabilities_array"
    add_check_constraint :worker_sessions,
      "health_state IS NULL OR health_state IN ('idle', 'busy', 'degraded')",
      name: "worker_sessions_health_state"
    add_check_constraint :worker_sessions,
      "(maximum_concurrency IS NULL AND available_concurrency IS NULL) OR " \
        "(maximum_concurrency BETWEEN 1 AND 16 AND available_concurrency BETWEEN 0 AND maximum_concurrency)",
      name: "worker_sessions_bounded_capacity"
  end
end
