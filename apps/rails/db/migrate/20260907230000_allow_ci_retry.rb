class AllowCiRetry < ActiveRecord::Migration[8.1]
  def up
    replace_terminal_constraint(waiting_outcome: true)
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance', 'repair_pull_request', 'resolve_bot_thread', 'retry_ci')", name: "effect_intents_kind"
  end
  def down
    execute "UPDATE reconciliations SET outcome = NULL WHERE state = 'waiting'"
    replace_terminal_constraint(waiting_outcome: false)
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance', 'repair_pull_request', 'resolve_bot_thread')", name: "effect_intents_kind"
  end

  private

  def replace_terminal_constraint(waiting_outcome:)
    remove_check_constraint :reconciliations, name: "reconciliations_terminal_payload"
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_terminal_payload"
      (state = 'succeeded' AND outcome IS NOT NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
      (state = 'failed' AND outcome IS NULL AND failure IS NOT NULL AND failure_category IS NOT NULL AND completed_at IS NOT NULL) OR
      (state IN ('cancelled', 'superseded') AND outcome IS NULL AND failure IS NULL AND failure_category IS NULL AND completed_at IS NOT NULL) OR
      (state = 'waiting' #{waiting_outcome ? "" : "AND outcome IS NULL"} AND completed_at IS NULL) OR
      (state IN ('queued', 'leased') AND outcome IS NULL AND completed_at IS NULL)
    SQL
  end
end
