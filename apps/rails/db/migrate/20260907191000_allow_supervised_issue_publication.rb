class AllowSupervisedIssuePublication < ActiveRecord::Migration[8.1]
  def up
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind IN ('issue_comment', 'publish_issue')", name: "effect_intents_kind"
  end

  def down
    remove_check_constraint :effect_intents, name: "effect_intents_kind"
    add_check_constraint :effect_intents, "kind = 'issue_comment'", name: "effect_intents_kind"
  end
end
