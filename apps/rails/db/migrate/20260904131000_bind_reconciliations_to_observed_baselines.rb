class BindReconciliationsToObservedBaselines < ActiveRecord::Migration[8.1]
  def up
    add_column :reconciliations, :observed_baseline, :string
    execute <<~SQL
      UPDATE reconciliations
      SET observed_baseline = 'generation:' || generation::text
      WHERE observed_baseline IS NULL
    SQL
    change_column_null :reconciliations, :observed_baseline, false
    add_check_constraint :reconciliations,
      "char_length(observed_baseline) BETWEEN 1 AND 255",
      name: "reconciliations_observed_baseline_bounds"
  end

  def down
    remove_check_constraint :reconciliations, name: "reconciliations_observed_baseline_bounds"
    remove_column :reconciliations, :observed_baseline
  end
end
