class RecordWorkerEventCursors < ActiveRecord::Migration[8.1]
  def change
    remove_check_constraint :resource_monitors, name: "resource_monitors_refresh_attempt_count"
    remove_check_constraint :resource_monitors, name: "resource_monitors_refresh_request"
    remove_check_constraint :resource_monitors, name: "resource_monitors_refresh_error_code"
    remove_columns :resource_monitors, :refresh_requested_generation, :refresh_requested_at, :refresh_attempt_count, :refresh_error_code, :prerequisite_recovery_checked_at, :last_seen_poll_cycle_token
    remove_check_constraint :repository_event_fanouts, name: "repository_event_fanouts_positive_generation"
    remove_column :repository_event_fanouts, :requested_generation
    add_column :resource_monitors, :event_cursor, :bigint, null: false, default: 0
    add_column :resource_monitors, :consumed_event_cursor, :bigint, null: false, default: 0
    add_column :task_attempts, :event_cursor, :bigint, null: false, default: 0
    add_check_constraint :resource_monitors, "consumed_event_cursor >= 0 AND event_cursor >= consumed_event_cursor", name: "resource_event_cursor_order"
  end
end
