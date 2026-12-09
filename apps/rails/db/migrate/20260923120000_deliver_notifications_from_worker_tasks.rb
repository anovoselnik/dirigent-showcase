class DeliverNotificationsFromWorkerTasks < ActiveRecord::Migration[8.1]
  IDENTITY_BOUNDS = <<~SQL.squish
    resource_number > 0
    AND char_length(head_sha) BETWEEN 40 AND 64
    AND char_length(workflow_fingerprint) BETWEEN 1 AND 255
    AND char_length(evidence_version) BETWEEN 1 AND 64
    AND char_length(provider_nonce) BETWEEN 1 AND 25
    AND ((state = 'failed' AND failure_code = 'missing_target' AND discord_notification_target_id IS NULL AND destination_channel_id IS NULL)
      OR (discord_notification_target_id IS NOT NULL AND destination_channel_id IS NOT NULL))
  SQL

  # Worker task reports are the only notification source. Reconciliation-owned
  # and record-only attention events have no current producer.
  def up
    execute "DELETE FROM notification_intents WHERE kind <> 'test' AND (task_id IS NULL OR kind NOT IN ('merge_ready', 'terminal_failure'))"
    execute "DELETE FROM notification_intents WHERE state = 'recorded'"
    %w[kind state kind_payload terminal_result].each do |name|
      remove_check_constraint :notification_intents, name: "notification_intents_#{name}"
    end
    remove_foreign_key :notification_intents, name: "notification_intents_reconciliation_tenant_fk"
    remove_index :notification_intents, name: "index_notification_intents_merge_ready_identity"
    remove_index :notification_intents, name: "index_notification_intents_workflow_identity"
    remove_column :notification_intents, :reconciliation_id
    add_check_constraint :notification_intents, "kind IN ('test', 'merge_ready', 'terminal_failure')", name: "notification_intents_kind"
    add_check_constraint :notification_intents, "state IN ('pending', 'delivering', 'retrying', 'delivered', 'failed', 'ambiguous')",
      name: "notification_intents_state"
    add_check_constraint :notification_intents, <<~SQL.squish, name: "notification_intents_kind_payload"
      (kind = 'test' AND initiated_by_id IS NOT NULL AND discord_notification_target_id IS NOT NULL AND destination_channel_id IS NOT NULL)
      OR (kind = 'merge_ready' AND initiated_by_id IS NULL AND task_id IS NOT NULL AND resource_kind = 'pull_request' AND #{IDENTITY_BOUNDS})
      OR (kind = 'terminal_failure' AND initiated_by_id IS NULL AND task_id IS NOT NULL AND resource_kind IN ('issue', 'pull_request') AND #{IDENTITY_BOUNDS})
    SQL
    add_check_constraint :notification_intents, <<~SQL.squish, name: "notification_intents_terminal_result"
      (state IN ('pending', 'delivering') AND completed_at IS NULL AND provider_message_id IS NULL)
      OR (state = 'retrying' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL AND run_after IS NOT NULL)
      OR (state = 'ambiguous' AND completed_at IS NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL)
      OR (state = 'delivered' AND completed_at IS NOT NULL AND provider_message_id IS NOT NULL AND failure_code IS NULL AND run_after IS NULL)
      OR (state = 'failed' AND completed_at IS NOT NULL AND provider_message_id IS NULL AND failure_code IS NOT NULL AND run_after IS NULL)
    SQL
    add_index :notification_intents, %i[project_id kind resource_kind resource_number head_sha workflow_fingerprint evidence_version],
      unique: true, where: "kind <> 'test'", name: "index_notification_intents_workflow_identity"
  end

  def down
    raise ActiveRecord::IrreversibleMigration
  end
end
