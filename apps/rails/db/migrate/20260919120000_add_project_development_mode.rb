class AddProjectDevelopmentMode < ActiveRecord::Migration[8.0]
  def change
    # NULL preserves the authority of every existing project until migration.
    add_column :projects, :development_mode, :string
    add_column :worker_sessions, :development_mode, :string
    add_column :projects, :development_policy_version, :integer, null: false, default: 0
    add_column :worker_sessions, :development_policy_version, :integer, null: false, default: 0
    add_check_constraint :projects, "development_mode IS NULL OR development_mode IN ('automatic', 'supervised', 'observation_only')", name: "projects_development_mode"
  end
end
