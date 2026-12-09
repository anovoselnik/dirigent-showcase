class AllowGuidanceEffects < ActiveRecord::Migration[8.1]
  def up
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance')", name: "effect_intents_kind"
    add_column :effect_intents, :verified_at, :datetime
    add_column :effect_intents, :self_event_baseline, :string
    remove_index :effect_intents, name: "index_effect_intents_on_provider_identity"
    add_index :effect_intents, :provider_identity, unique: true,
      where: "provider_identity IS NOT NULL AND kind <> 'request_guidance'", name: "index_effect_intents_on_provider_identity"
    add_index :effect_intents, :provider_identity, where: "kind = 'request_guidance'", name: "index_guidance_intents_on_provider_identity"
  end

  def down
    remove_index :effect_intents, name: "index_guidance_intents_on_provider_identity"
    remove_index :effect_intents, name: "index_effect_intents_on_provider_identity"
    add_index :effect_intents, :provider_identity, unique: true,
      where: "provider_identity IS NOT NULL", name: "index_effect_intents_on_provider_identity"
    remove_column :effect_intents, :verified_at
    remove_column :effect_intents, :self_event_baseline
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue')", name: "effect_intents_kind"
  end
end
