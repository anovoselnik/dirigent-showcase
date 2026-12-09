# A worker authenticates with its user's machine login plus the project, so
# per-repository pairing and project credentials are dropped, not translated.
# Sessions opened before keep their history without a machine login.
class ReplaceProjectCredentialsWithMachineLogins < ActiveRecord::Migration[8.1]
  def up
    remove_foreign_key :worker_sessions, name: "worker_sessions_credential_project_fk"
    remove_reference :worker_sessions, :worker_credential, index: true, foreign_key: true
    add_reference :worker_sessions, :machine_login, foreign_key: { on_delete: :nullify }
    drop_table :worker_pairings
    # Legacy API keys are no longer imported; their mappings would point at
    # the dropped table.
    execute "DELETE FROM legacy_id_mappings WHERE target_type = 'WorkerCredential'"
    drop_table :worker_credentials
  end

  def down
    raise ActiveRecord::IrreversibleMigration
  end
end
