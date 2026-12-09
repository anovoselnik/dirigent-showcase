class AddPullRequestSelection < ActiveRecord::Migration[8.1]
  def change
    add_column :projects, :selection_policy, :jsonb, null: false,
      default: { excluded_authors: [], excluded_labels: [] }
    add_column :resource_monitors, :selected, :boolean, null: false, default: true
    add_column :resource_monitors, :exclusion_reason, :string
    add_column :resource_monitors, :selection_snapshot, :jsonb, null: false, default: {}
  end
end
