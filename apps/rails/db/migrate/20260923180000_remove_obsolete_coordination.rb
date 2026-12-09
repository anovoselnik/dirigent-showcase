# The worker owns selection, care and retries through durable tasks and
# attempts. Rails no longer stores reconciliation generations, job leases,
# effect intents, negotiated capabilities, worker capacity or the resource
# selection snapshots those paths maintained. Superseded records are dropped
# rather than migrated; workers must use the current protocol and setup.
class RemoveObsoleteCoordination < ActiveRecord::Migration[8.1]
  def up
    drop_table :effect_intents
    drop_table :reconciliations

    remove_check_constraint :resource_monitors, name: "resource_monitors_generation_order"
    remove_check_constraint :resource_monitors, name: "resource_monitors_observed_baseline_bounds"
    remove_check_constraint :resource_monitors, name: "resource_monitors_request_source"
    remove_columns :resource_monitors, :requested_generation, :processed_generation, :observed_baseline,
      :selection_snapshot, :exclusion_reason, :observation_pending, :dependency_blocked_reason,
      :dependency_state_digest, :dependency_error, :last_request_source, :last_requested_at

    remove_index :task_attempts, name: "index_task_attempts_on_claim_id_and_lease_epoch"
    remove_columns :task_attempts, :claim_id, :lease_epoch, :lease_token_digest

    remove_check_constraint :worker_sessions, name: "worker_sessions_bounded_capacity"
    remove_check_constraint :worker_sessions, name: "worker_sessions_capabilities_array"
    remove_check_constraint :worker_sessions, name: "worker_sessions_protocol_version"
    remove_columns :worker_sessions, :capabilities, :maximum_concurrency, :available_concurrency
    # Released sessions keep the protocol they used; new sessions are validated
    # against the single current protocol revision by the application.
    add_check_constraint :worker_sessions, "char_length(protocol_version) BETWEEN 1 AND 32", name: "worker_sessions_protocol_version"

    remove_check_constraint :repository_events, name: "repository_events_observed_baseline_bounds"
    remove_column :repository_events, :observed_baseline

    # Body declarations are read by the worker from current GitHub content;
    # Rails keeps only the project's configured links.
    execute "DELETE FROM resource_dependencies WHERE source <> 'configured'"
    remove_index :resource_dependencies, name: "index_resource_dependencies_identity"
    remove_check_constraint :resource_dependencies, name: "resource_dependencies_source"
    remove_column :resource_dependencies, :source
    add_index :resource_dependencies, %i[project_id prerequisite_id dependent_id], unique: true, name: "index_resource_dependencies_identity"

    # Task controls replace the reconciliation scope; effect endpoints are gone.
    execute <<~SQL.squish
      UPDATE worker_credentials SET scopes = COALESCE((
        SELECT jsonb_agg(DISTINCT CASE scope WHEN 'reconciliation:write' THEN 'task:write' ELSE scope END)
        FROM jsonb_array_elements_text(worker_credentials.scopes) AS scope
        WHERE scope <> 'effect:write'
      ), '[]'::jsonb)
    SQL
  end

  def down
    raise ActiveRecord::IrreversibleMigration
  end
end
