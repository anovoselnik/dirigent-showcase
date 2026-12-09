class RegisterProjectExecutionOwners < ActiveRecord::Migration[8.1]
  def change
    remove_index :repository_bindings, name: "index_repository_bindings_on_org_provider_repository"
    remove_index :repository_bindings, name: "index_repository_bindings_on_org_provider_full_name"
    add_column :worker_sessions, :engine_id, :uuid
    add_column :worker_sessions, :run_id, :uuid
    add_column :worker_sessions, :owner, :string, limit: 200
    add_column :worker_sessions, :released_at, :datetime
    add_index :worker_sessions, :run_id, unique: true
    add_reference :projects, :execution_session, foreign_key: { to_table: :worker_sessions, on_delete: :nullify }

    # The key lives on projects so mode changes and binding changes participate
    # in the same database uniqueness constraint, including cross-organization binds.
    add_column :projects, :writable_repository_id, :string
    add_index :projects, :writable_repository_id, unique: true
    execute <<~SQL
      UPDATE projects SET writable_repository_id = repository_bindings.provider || ':' || repository_bindings.provider_repository_id
      FROM repository_bindings WHERE repository_bindings.project_id = projects.id
        AND projects.development_mode != 'observation_only'
    SQL
  end
end
