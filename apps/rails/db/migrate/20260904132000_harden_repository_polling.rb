class HardenRepositoryPolling < ActiveRecord::Migration[8.1]
  def change
    add_column :repository_bindings, :webhook_health, :string, null: false, default: "pending"
    add_column :repository_bindings, :poll_started_at, :datetime
    add_column :repository_bindings, :poll_resource_kind, :string, null: false, default: "issues"
    add_column :repository_bindings, :poll_page, :integer, null: false, default: 1
    remove_check_constraint :repository_bindings, name: "repository_bindings_monitoring_state"
    add_check_constraint :repository_bindings,
      "monitoring_state IN ('pending', 'polling', 'healthy', 'waiting')",
      name: "repository_bindings_monitoring_state"
    add_check_constraint :repository_bindings,
      "webhook_health IN ('pending', 'healthy', 'degraded')",
      name: "repository_bindings_webhook_health"
    add_check_constraint :repository_bindings,
      "poll_resource_kind IN ('issues', 'pull_requests')",
      name: "repository_bindings_poll_resource_kind"
    add_check_constraint :repository_bindings,
      "poll_page BETWEEN 1 AND 100000",
      name: "repository_bindings_poll_page_bounds"
  end
end
