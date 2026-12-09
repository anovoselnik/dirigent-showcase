class AllowPreviewPrMaintenance < ActiveRecord::Migration[8.1]
  def up
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance', 'repair_pull_request', 'resolve_bot_thread')", name: "effect_intents_kind"
  end

  def down
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance')", name: "effect_intents_kind"
  end
end
