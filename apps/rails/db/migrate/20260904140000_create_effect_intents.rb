class CreateEffectIntents < ActiveRecord::Migration[8.1]
  def change
    add_column :repository_bindings, :provider_installation_id, :string
    add_check_constraint :repository_bindings,
      "provider_installation_id IS NULL OR char_length(provider_installation_id) BETWEEN 1 AND 100",
      name: "repository_bindings_installation_id_bounds"

    create_table :effect_intents do |t|
      t.references :organization, null: false, foreign_key: { on_delete: :cascade }
      t.references :project, null: false, foreign_key: { on_delete: :cascade }
      t.references :resource_monitor, null: false, foreign_key: { on_delete: :cascade }
      t.references :reconciliation, null: false, foreign_key: { on_delete: :restrict }
      t.references :worker_session, null: false, foreign_key: { on_delete: :restrict }
      t.string :public_id, null: false
      t.string :kind, null: false
      t.string :target_kind, null: false
      t.bigint :target_number, null: false
      t.string :expected_baseline, null: false
      t.string :baseline_digest, null: false
      t.string :parameters_digest, null: false
      t.string :idempotency_key, null: false
      t.string :state, null: false, default: "pending_authorization"
      t.string :authorization_public_id, null: false
      t.datetime :authorization_expires_at
      t.string :provider_identity
      t.string :failure_code
      t.string :recovery_outcome
      t.bigint :verification_generation
      t.datetime :completed_at
      t.timestamps

      t.check_constraint "kind = 'issue_comment'", name: "effect_intents_kind"
      t.check_constraint "target_kind IN ('issue', 'pull_request')", name: "effect_intents_target_kind"
      t.check_constraint "target_number > 0", name: "effect_intents_positive_target"
      t.check_constraint "state IN ('pending_authorization', 'authorized', 'recovery_required', 'succeeded', 'failed')",
        name: "effect_intents_state"
      t.check_constraint "baseline_digest ~ '^[0-9a-f]{64}$' AND parameters_digest ~ '^[0-9a-f]{64}$'",
        name: "effect_intents_digest_format"
      t.check_constraint "char_length(expected_baseline) BETWEEN 1 AND 255",
        name: "effect_intents_baseline_bounds"
      t.check_constraint "char_length(idempotency_key) BETWEEN 1 AND 128",
        name: "effect_intents_idempotency_bounds"
      t.check_constraint <<~SQL.squish, name: "effect_intents_completion"
        (state = 'succeeded' AND provider_identity IS NOT NULL AND completed_at IS NOT NULL AND
          verification_generation IS NOT NULL) OR
        (state = 'failed' AND failure_code IS NOT NULL AND completed_at IS NOT NULL AND
          provider_identity IS NULL AND verification_generation IS NULL) OR
        (state IN ('pending_authorization', 'authorized', 'recovery_required') AND completed_at IS NULL AND
          verification_generation IS NULL)
      SQL
    end

    add_index :effect_intents, :public_id, unique: true
    add_index :effect_intents, :authorization_public_id, unique: true
    add_index :effect_intents,
      %i[project_id kind target_kind target_number idempotency_key],
      unique: true,
      name: "index_effect_intents_on_project_effect_idempotency"
    add_index :effect_intents, :provider_identity, unique: true, where: "provider_identity IS NOT NULL"
    add_index :effect_intents, %i[organization_id project_id id], unique: true,
      name: "index_effect_intents_on_org_project_id"
    add_foreign_key :effect_intents,
      :resource_monitors,
      column: %i[organization_id project_id resource_monitor_id],
      primary_key: %i[organization_id project_id id],
      name: "effect_intents_monitor_tenant_fk",
      on_delete: :cascade
    add_foreign_key :effect_intents,
      :reconciliations,
      column: %i[organization_id project_id reconciliation_id],
      primary_key: %i[organization_id project_id id],
      name: "effect_intents_reconciliation_tenant_fk",
      on_delete: :restrict
    add_foreign_key :effect_intents,
      :worker_sessions,
      column: %i[organization_id project_id worker_session_id],
      primary_key: %i[organization_id project_id id],
      name: "effect_intents_session_tenant_fk",
      on_delete: :restrict

    remove_check_constraint :resource_monitors, name: "resource_monitors_request_source"
    add_check_constraint :resource_monitors,
      "last_request_source IS NULL OR last_request_source IN ('webhook', 'poll', 'startup', 'effect')",
      name: "resource_monitors_request_source"
  end
end
