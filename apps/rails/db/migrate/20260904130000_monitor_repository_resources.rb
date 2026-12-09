class MonitorRepositoryResources < ActiveRecord::Migration[8.1]
  def change
    change_table :repository_bindings, bulk: true do |t|
      t.string :monitoring_state, null: false, default: "pending"
      t.string :monitoring_error_code
      t.integer :monitoring_attempt_count, null: false, default: 0
      t.datetime :last_polled_at
      t.datetime :last_webhook_at
      t.datetime :next_poll_at
      t.integer :rate_limit_remaining
      t.datetime :rate_limit_reset_at
    end
    add_check_constraint :repository_bindings,
      "monitoring_state IN ('pending', 'healthy', 'waiting')",
      name: "repository_bindings_monitoring_state"
    add_check_constraint :repository_bindings,
      "monitoring_attempt_count BETWEEN 0 AND 10",
      name: "repository_bindings_monitoring_attempt_bounds"
    add_check_constraint :repository_bindings,
      "monitoring_error_code IS NULL OR char_length(monitoring_error_code) BETWEEN 1 AND 100",
      name: "repository_bindings_monitoring_error_bounds"
    add_check_constraint :repository_bindings,
      "rate_limit_remaining IS NULL OR rate_limit_remaining >= 0",
      name: "repository_bindings_rate_limit_remaining"
    add_index :repository_bindings, %i[monitoring_state next_poll_at],
      name: "index_repository_bindings_on_monitoring_schedule"

    add_column :repository_events, :observation_key, :string
    add_check_constraint :repository_events,
      "observation_key IS NULL OR char_length(observation_key) BETWEEN 1 AND 255",
      name: "repository_events_observation_key_bounds"
    remove_check_constraint :repository_events, name: "repository_events_source"
    add_check_constraint :repository_events,
      "((source = 'webhook' AND github_webhook_delivery_id IS NOT NULL) OR " \
        "(source IN ('poll', 'startup') AND github_webhook_delivery_id IS NULL))",
      name: "repository_events_source"

    add_column :resource_monitors, :observation_key, :string
    add_check_constraint :resource_monitors,
      "observation_key IS NULL OR char_length(observation_key) BETWEEN 1 AND 255",
      name: "resource_monitors_observation_key_bounds"
    remove_check_constraint :resource_monitors, name: "resource_monitors_request_source"
    add_check_constraint :resource_monitors,
      "last_request_source IS NULL OR last_request_source IN ('webhook', 'poll', 'startup')",
      name: "resource_monitors_request_source"
  end
end
