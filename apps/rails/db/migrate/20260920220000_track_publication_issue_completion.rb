class TrackPublicationIssueCompletion < ActiveRecord::Migration[8.1]
  def change
    add_column :effect_intents, :issue_completion_state, :string
    add_column :effect_intents, :issue_completion_reason, :string
    add_column :effect_intents, :issue_completion_checked_at, :datetime
    add_check_constraint :effect_intents,
      "issue_completion_state IS NULL OR (kind = 'publish_issue' AND issue_completion_state IN ('awaiting_merge', 'closed_unmerged', 'recovery_required', 'completed'))",
      name: "effect_intents_issue_completion_state"
  end
end
