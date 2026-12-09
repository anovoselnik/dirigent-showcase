class AddRecoveryBaselineToEffectIntents < ActiveRecord::Migration[8.1]
  def change
    add_column :effect_intents, :recovery_expected_baseline, :string
    add_check_constraint :effect_intents,
      "recovery_expected_baseline IS NULL OR char_length(recovery_expected_baseline) BETWEEN 1 AND 255",
      name: "effect_intents_recovery_baseline_bounds"
  end
end
