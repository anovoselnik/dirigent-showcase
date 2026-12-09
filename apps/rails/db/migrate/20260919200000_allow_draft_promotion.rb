class AllowDraftPromotion < ActiveRecord::Migration[8.1]
  def up
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue', 'request_guidance', 'repair_pull_request', 'resolve_bot_thread', 'retry_ci', 'update_pull_request', 'rebase_pull_request', 'promote_pull_request')", name: "effect_intents_kind"
  end

  def down
    raise ActiveRecord::IrreversibleMigration, "Promotion intents must retain their recovery history"
  end
end
