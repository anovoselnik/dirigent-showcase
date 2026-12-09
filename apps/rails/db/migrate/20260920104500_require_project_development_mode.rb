class RequireProjectDevelopmentMode < ActiveRecord::Migration[8.1]
  def up
    execute "UPDATE projects SET development_mode = 'automatic' WHERE development_mode IS NULL"
    change_column_default :projects, :development_mode, from: nil, to: "automatic"
    change_column_null :projects, :development_mode, false
    remove_check_constraint :projects, name: "projects_development_mode"
    add_check_constraint :projects,
      "development_mode IN ('automatic', 'supervised', 'observation_only')",
      name: "projects_development_mode"

    execute <<~SQL
      UPDATE worker_sessions
      SET development_mode = projects.development_mode
      FROM projects
      WHERE worker_sessions.project_id = projects.id
        AND worker_sessions.development_mode IS NULL
    SQL
    change_column_default :worker_sessions, :development_mode, from: nil, to: "automatic"
    change_column_null :worker_sessions, :development_mode, false
    add_check_constraint :worker_sessions,
      "development_mode IN ('automatic', 'supervised', 'observation_only')",
      name: "worker_sessions_development_mode"
  end

  def down
    raise ActiveRecord::IrreversibleMigration, "Nullable project development policy is no longer supported"
  end
end
