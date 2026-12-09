class AddEffectPolicyAndPayload < ActiveRecord::Migration[8.1]
  def change
    add_column :projects, :effect_policy, :jsonb, null: false,
      default: { "enabled" => false, "allowed_kinds" => [] }
    add_check_constraint :projects,
      "jsonb_typeof(effect_policy) = 'object' AND effect_policy ? 'enabled' AND effect_policy ? 'allowed_kinds'",
      name: "projects_effect_policy_shape"

    add_column :effect_intents, :parameters, :jsonb, null: false, default: {}
    add_check_constraint :effect_intents,
      "jsonb_typeof(parameters) = 'object' AND parameters ? 'body' AND " \
        "jsonb_typeof(parameters->'body') = 'string' AND char_length(parameters->>'body') BETWEEN 1 AND 4000",
      name: "effect_intents_parameters_shape"
  end
end
