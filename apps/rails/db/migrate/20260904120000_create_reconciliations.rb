class CreateReconciliations < ActiveRecord::Migration[8.1]
  def change
    create_table :reconciliations do |t|
      t.references :organization, null: false, foreign_key: { on_delete: :cascade }
      t.references :project, null: false, foreign_key: { on_delete: :cascade }
      t.references :resource_monitor, null: false, foreign_key: { on_delete: :cascade }
      t.references :worker_session, null: true, foreign_key: { on_delete: :restrict }
      t.string :public_id, null: false
      t.bigint :generation, null: false
      t.string :state, null: false, default: "queued"
      t.bigint :lease_epoch, null: false, default: 0
      t.string :lease_token_digest
      t.datetime :lease_expires_at
      t.jsonb :outcome
      t.jsonb :failure
      t.datetime :started_at
      t.datetime :completed_at
      t.timestamps

      t.check_constraint "generation > 0", name: "reconciliations_positive_generation"
      t.check_constraint "lease_epoch >= 0", name: "reconciliations_nonnegative_lease_epoch"
      t.check_constraint "state IN ('queued', 'leased', 'succeeded', 'failed', 'cancelled', 'superseded')",
        name: "reconciliations_state"
      t.check_constraint <<~SQL.squish, name: "reconciliations_lease_completeness"
        (state = 'leased' AND worker_session_id IS NOT NULL AND lease_token_digest IS NOT NULL AND
          lease_expires_at IS NOT NULL AND completed_at IS NULL) OR
        (state <> 'leased' AND lease_token_digest IS NULL AND lease_expires_at IS NULL)
      SQL
      t.check_constraint "outcome IS NULL OR jsonb_typeof(outcome) = 'object'",
        name: "reconciliations_outcome_object"
      t.check_constraint "failure IS NULL OR jsonb_typeof(failure) = 'object'",
        name: "reconciliations_failure_object"
      t.check_constraint <<~SQL.squish, name: "reconciliations_terminal_payload"
        (state = 'succeeded' AND outcome IS NOT NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
        (state = 'failed' AND outcome IS NULL AND failure IS NOT NULL AND completed_at IS NOT NULL) OR
        (state IN ('cancelled', 'superseded') AND outcome IS NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
        (state IN ('queued', 'leased') AND outcome IS NULL AND failure IS NULL AND completed_at IS NULL)
      SQL
    end

    add_index :reconciliations, :public_id, unique: true
    add_index :reconciliations, %i[resource_monitor_id generation], unique: true
    add_index :reconciliations, :resource_monitor_id,
      unique: true,
      where: "state = 'leased'",
      name: "index_reconciliations_one_lease_per_resource"
    add_index :reconciliations, %i[organization_id project_id id], unique: true,
      name: "index_reconciliations_on_org_project_id"
    add_foreign_key :reconciliations,
      :resource_monitors,
      column: %i[organization_id project_id resource_monitor_id],
      primary_key: %i[organization_id project_id id],
      name: "reconciliations_monitor_tenant_fk",
      on_delete: :cascade
    add_foreign_key :reconciliations,
      :worker_sessions,
      column: %i[organization_id project_id worker_session_id],
      primary_key: %i[organization_id project_id id],
      name: "reconciliations_session_tenant_fk",
      on_delete: :restrict
  end
end
