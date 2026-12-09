class DeliverMergeReadyNotifications < ActiveRecord::Migration[8.1]
  def change
    change_column_null :notification_intents, :initiated_by_id, true
    change_column_null :notification_intents, :delivery_attempted_at, true
    change_column_null :notification_intents, :discord_notification_target_id, true
    change_column_null :notification_intents, :destination_channel_id, true

    add_reference :notification_intents, :reconciliation
    add_column :notification_intents, :resource_kind, :string
    add_column :notification_intents, :resource_number, :bigint
    add_column :notification_intents, :head_sha, :string
    add_column :notification_intents, :workflow_fingerprint, :string
    add_column :notification_intents, :evidence_version, :string
    add_column :notification_intents, :message_payload, :jsonb, null: false, default: {}
    add_column :notification_intents, :provider_thread_id, :string
    add_column :notification_intents, :provider_nonce, :string
    add_column :notification_intents, :attempt_count, :integer, null: false, default: 0
    add_column :notification_intents, :run_after, :datetime
    add_foreign_key :notification_intents,
      :reconciliations,
      column: %i[organization_id project_id reconciliation_id],
      primary_key: %i[organization_id project_id id],
      name: "notification_intents_reconciliation_tenant_fk",
      on_delete: :restrict

    reversible do |direction|
      direction.up do
        remove_check_constraint :notification_intents, name: "notification_intents_kind"
        remove_check_constraint :notification_intents, name: "notification_intents_state"
        remove_check_constraint :notification_intents, name: "notification_intents_terminal_result"
        remove_check_constraint :notification_intents, name: "notification_intents_failure_code"
        add_check_constraint :notification_intents,
          "kind IN ('test', 'merge_ready')",
          name: "notification_intents_kind"
        add_check_constraint :notification_intents,
          "state IN ('pending', 'delivering', 'retrying', 'delivered', 'failed', 'ambiguous')",
          name: "notification_intents_state"
        add_check_constraint :notification_intents,
          "failure_code IS NULL OR failure_code IN ('reconnect_required', 'missing_bot', 'missing_permission', 'rate_limited', 'temporary_failure', 'ambiguous_result', 'missing_target')",
          name: "notification_intents_failure_code"
      end
      direction.down do
        remove_check_constraint :notification_intents, name: "notification_intents_kind"
        remove_check_constraint :notification_intents, name: "notification_intents_state"
        remove_check_constraint :notification_intents, name: "notification_intents_terminal_result"
        remove_check_constraint :notification_intents, name: "notification_intents_failure_code"
        add_check_constraint :notification_intents, "kind = 'test'", name: "notification_intents_kind"
        add_check_constraint :notification_intents,
          "state IN ('pending', 'delivered', 'failed')",
          name: "notification_intents_state"
        add_check_constraint :notification_intents,
          "failure_code IS NULL OR failure_code IN ('reconnect_required', 'missing_bot', 'missing_permission', 'rate_limited', 'temporary_failure')",
          name: "notification_intents_failure_code"
        add_check_constraint :notification_intents,
          <<~SQL.squish,
            (state = 'pending' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NULL)
            OR (state = 'delivered' AND completed_at IS NOT NULL AND provider_message_id IS NOT NULL AND failure_code IS NULL)
            OR (state = 'failed' AND completed_at IS NOT NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL)
          SQL
          name: "notification_intents_terminal_result"
      end
    end
    add_check_constraint :notification_intents,
      "attempt_count BETWEEN 0 AND 10",
      name: "notification_intents_attempt_count"
    add_check_constraint :notification_intents,
      "jsonb_typeof(message_payload) = 'object'",
      name: "notification_intents_message_payload_object"
    reversible do |direction|
      direction.up do
        add_check_constraint :notification_intents,
          <<~SQL.squish,
            (state IN ('pending', 'delivering') AND completed_at IS NULL AND provider_message_id IS NULL)
            OR (state = 'retrying' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL AND run_after IS NOT NULL)
            OR (state = 'ambiguous' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL)
            OR (state = 'delivered' AND completed_at IS NOT NULL AND provider_message_id IS NOT NULL AND failure_code IS NULL AND run_after IS NULL)
            OR (state = 'failed' AND completed_at IS NOT NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL AND run_after IS NULL)
          SQL
          name: "notification_intents_terminal_result"
      end
    end
    add_check_constraint :notification_intents,
      <<~SQL.squish,
        (kind = 'test' AND initiated_by_id IS NOT NULL AND discord_notification_target_id IS NOT NULL
          AND destination_channel_id IS NOT NULL)
        OR (kind = 'merge_ready' AND initiated_by_id IS NULL AND reconciliation_id IS NOT NULL
          AND resource_kind = 'pull_request' AND resource_number > 0
          AND char_length(head_sha) BETWEEN 40 AND 64 AND char_length(workflow_fingerprint) BETWEEN 1 AND 255
          AND char_length(evidence_version) BETWEEN 1 AND 64 AND char_length(provider_nonce) BETWEEN 1 AND 25
          AND ((state = 'failed' AND failure_code = 'missing_target'
            AND discord_notification_target_id IS NULL AND destination_channel_id IS NULL)
            OR (discord_notification_target_id IS NOT NULL AND destination_channel_id IS NOT NULL)))
      SQL
      name: "notification_intents_kind_payload"

    add_index :notification_intents,
      %i[project_id resource_kind resource_number head_sha workflow_fingerprint evidence_version],
      unique: true,
      where: "kind = 'merge_ready'",
      name: "index_notification_intents_merge_ready_identity"
    add_index :notification_intents, %i[state run_after], name: "index_notification_intents_delivery_due"
    add_index :discord_notification_targets, %i[project_id id], unique: true,
      name: "index_discord_targets_on_project_and_id"
    add_foreign_key :notification_intents,
      :discord_notification_targets,
      column: %i[project_id discord_notification_target_id],
      primary_key: %i[project_id id],
      name: "notification_intents_target_project_fk"

    create_table :discord_pull_request_threads do |t|
      t.references :organization, null: false, foreign_key: { on_delete: :cascade }
      t.references :project, null: false, foreign_key: { on_delete: :cascade }
      t.references :discord_notification_target, null: false, foreign_key: { on_delete: :cascade }
      t.bigint :pull_request_number, null: false
      t.string :channel_id, null: false
      t.string :thread_channel_id, null: false
      t.string :anchor_message_id, null: false
      t.timestamps
    end
    add_index :discord_pull_request_threads, %i[project_id pull_request_number], unique: true,
      name: "index_discord_pr_threads_on_project_and_number"
    add_check_constraint :discord_pull_request_threads,
      "pull_request_number > 0 AND char_length(channel_id) BETWEEN 1 AND 100 AND char_length(thread_channel_id) BETWEEN 1 AND 100 AND char_length(anchor_message_id) BETWEEN 1 AND 100",
      name: "discord_pull_request_threads_identity_bounds"
    add_foreign_key :discord_pull_request_threads,
      :projects,
      column: %i[organization_id project_id],
      primary_key: %i[organization_id id],
      name: "discord_pr_threads_project_organization_fk",
      on_delete: :cascade
    add_foreign_key :discord_pull_request_threads,
      :discord_notification_targets,
      column: %i[organization_id discord_notification_target_id],
      primary_key: %i[organization_id id],
      name: "discord_pr_threads_target_organization_fk",
      on_delete: :cascade
    add_foreign_key :discord_pull_request_threads,
      :discord_notification_targets,
      column: %i[project_id discord_notification_target_id],
      primary_key: %i[project_id id],
      name: "discord_pr_threads_target_project_fk",
      on_delete: :cascade
  end
end
