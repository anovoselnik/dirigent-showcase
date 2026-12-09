class AddIneligibleReconciliationFailureCategory < ActiveRecord::Migration[8.1]
  def change
    remove_check_constraint :reconciliations, name: "reconciliations_failure_category"
    add_check_constraint :reconciliations, <<~SQL.squish, name: "reconciliations_failure_category"
      failure_category IS NULL OR failure_category IN (
        'network', 'github', 'coordinator', 'provider', 'invalid_configuration',
        'missing_skill', 'permission_denied', 'safety_check_failed', 'ineligible', 'needs_human'
      )
    SQL
  end
end
