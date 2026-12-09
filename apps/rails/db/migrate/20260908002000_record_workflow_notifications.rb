class RecordWorkflowNotifications < ActiveRecord::Migration[8.1]
  def up
    extend_constraint("kind", "kind IN ('terminal_failure', 'needs_human', 'recovery_required')")
    extend_constraint("state", "state = 'recorded'")
    extend_constraint("terminal_result", "state = 'recorded' AND completed_at IS NOT NULL AND provider_message_id IS NULL AND failure_code IS NULL AND run_after IS NULL")
    extend_constraint("kind_payload", <<~SQL.squish)
      kind IN ('terminal_failure', 'needs_human', 'recovery_required') AND initiated_by_id IS NULL
      AND reconciliation_id IS NOT NULL AND resource_kind IN ('issue', 'pull_request') AND resource_number > 0
      AND char_length(head_sha) BETWEEN 40 AND 64 AND char_length(workflow_fingerprint) BETWEEN 1 AND 255
      AND char_length(evidence_version) BETWEEN 1 AND 64 AND char_length(provider_nonce) BETWEEN 1 AND 25
      AND ((kind = 'needs_human' AND state = 'recorded' AND discord_notification_target_id IS NULL AND destination_channel_id IS NULL)
        OR (state = 'failed' AND failure_code = 'missing_target' AND discord_notification_target_id IS NULL AND destination_channel_id IS NULL)
        OR (discord_notification_target_id IS NOT NULL AND destination_channel_id IS NOT NULL))
    SQL
    add_index :notification_intents, %i[project_id resource_kind resource_number head_sha kind workflow_fingerprint evidence_version],
      unique: true, where: "kind IN ('terminal_failure', 'needs_human', 'recovery_required')", name: "index_notification_intents_workflow_identity"
  end

  private

  def extend_constraint(suffix, expression)
    name = "notification_intents_#{suffix}"
    previous = connection.check_constraints(:notification_intents).find { |constraint| constraint.name == name }.expression
    remove_check_constraint :notification_intents, name: name
    add_check_constraint :notification_intents, "(#{previous}) OR (#{expression})", name: name
  end
end
