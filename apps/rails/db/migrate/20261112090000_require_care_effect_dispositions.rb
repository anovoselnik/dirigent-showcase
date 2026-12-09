# The worker contract now requires a disposition on every proposed care effect,
# and stored care outcomes are echoed to the worker under that contract. Effects
# recorded without one receive the explicit empty value.
class RequireCareEffectDispositions < ActiveRecord::Migration[8.1]
  def up
    execute <<~SQL
      UPDATE tasks
      SET outcome = jsonb_set(outcome, '{care,proposed_effects}', (
        SELECT jsonb_agg(CASE WHEN effect ? 'disposition' THEN effect ELSE effect || '{"disposition":"none"}'::jsonb END ORDER BY position)
        FROM jsonb_array_elements(outcome #> '{care,proposed_effects}') WITH ORDINALITY AS effects(effect, position)
      ))
      WHERE jsonb_typeof(outcome #> '{care,proposed_effects}') = 'array'
        AND EXISTS (
          SELECT 1 FROM jsonb_array_elements(outcome #> '{care,proposed_effects}') AS effect
          WHERE NOT effect ? 'disposition'
        )
    SQL
  end

  def down
  end
end
