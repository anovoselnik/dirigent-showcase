class PersistReconciliationWaitsAndCancellation < ActiveRecord::Migration[8.1]
  def change
    remove_check_constraint :reconciliations,
      "state IN ('queued', 'leased', 'succeeded', 'failed', 'cancelled', 'superseded')",
      name: "reconciliations_state"
    remove_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_terminal_payload"
      (state = 'succeeded' AND outcome IS NOT NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
      (state = 'failed' AND outcome IS NULL AND failure IS NOT NULL AND completed_at IS NOT NULL) OR
      (state IN ('cancelled', 'superseded') AND outcome IS NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
      (state IN ('queued', 'leased') AND outcome IS NULL AND failure IS NULL AND completed_at IS NULL)
    SQL

    add_column :reconciliations, :attempt_count, :integer, null: false, default: 0
    add_column :reconciliations, :attempt_limit, :integer, null: false, default: 3
    add_column :reconciliations, :failure_category, :string
    add_column :reconciliations, :waiting_reason, :string
    add_column :reconciliations, :run_after, :datetime
    add_column :reconciliations, :cancelled_at, :datetime
    add_reference :reconciliations, :cancelled_by, foreign_key: { to_table: :users, on_delete: :restrict }

    reversible do |direction|
      direction.up do
        execute <<~SQL.squish
          UPDATE reconciliations
          SET attempt_count = 1
          WHERE state <> 'queued'
        SQL
        execute <<~SQL.squish
          UPDATE reconciliations
          SET failure_category = CASE
            WHEN failure->>'retryable' = 'true' THEN 'coordinator'
            ELSE 'needs_human'
          END
          WHERE state = 'failed'
        SQL
      end
    end

    add_check_constraint :reconciliations,
      "state IN ('queued', 'leased', 'waiting', 'succeeded', 'failed', 'cancelled', 'superseded')",
      name: "reconciliations_state"
    add_check_constraint :reconciliations,
      "attempt_count >= 0 AND attempt_count <= attempt_limit AND attempt_limit BETWEEN 1 AND 10",
      name: "reconciliations_attempt_bounds"
    add_check_constraint :reconciliations,
      "waiting_reason IS NULL OR char_length(waiting_reason) BETWEEN 1 AND 200",
      name: "reconciliations_waiting_reason_bounds"
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_failure_category"
      failure_category IS NULL OR failure_category IN (
        'network', 'github', 'coordinator', 'provider', 'invalid_configuration',
        'missing_skill', 'permission_denied', 'safety_check_failed', 'needs_human'
      )
    SQL
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_waiting_completeness"
      (state = 'waiting' AND waiting_reason IS NOT NULL AND run_after IS NOT NULL) OR
      (state <> 'waiting' AND waiting_reason IS NULL AND run_after IS NULL)
    SQL
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_cancellation_completeness"
      (state = 'cancelled' AND cancelled_at IS NOT NULL) OR
      (state <> 'cancelled' AND cancelled_at IS NULL AND cancelled_by_id IS NULL)
    SQL
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_terminal_payload"
      (state = 'succeeded' AND outcome IS NOT NULL AND failure IS NULL AND completed_at IS NOT NULL) OR
      (state = 'failed' AND outcome IS NULL AND failure IS NOT NULL AND failure_category IS NOT NULL AND completed_at IS NOT NULL) OR
      (state IN ('cancelled', 'superseded') AND outcome IS NULL AND failure IS NULL AND failure_category IS NULL AND completed_at IS NOT NULL) OR
      (state = 'waiting' AND outcome IS NULL AND completed_at IS NULL) OR
      (state IN ('queued', 'leased') AND outcome IS NULL AND completed_at IS NULL)
    SQL

    add_index :reconciliations, %i[state run_after], name: "index_reconciliations_due"
  end
end
