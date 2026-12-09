class TrackReconciliationRefreshes < ActiveRecord::Migration[8.0]
  def change
    add_column :resource_monitors, :refresh_requested_generation, :bigint
    add_column :resource_monitors, :refresh_requested_at, :datetime
    add_column :resource_monitors, :refresh_attempt_count, :integer, null: false, default: 0
    add_column :resource_monitors, :refresh_error_code, :string

    add_check_constraint :resource_monitors,
      "refresh_attempt_count >= 0 AND refresh_attempt_count <= 3",
      name: "resource_monitors_refresh_attempt_count"
    refresh_request_constraint = <<~SQL.squish
      (refresh_requested_generation IS NULL AND refresh_requested_at IS NULL AND refresh_attempt_count = 0 AND refresh_error_code IS NULL) OR
      (refresh_requested_generation >= 1 AND refresh_requested_at IS NOT NULL)
    SQL
    add_check_constraint :resource_monitors, refresh_request_constraint,
      name: "resource_monitors_refresh_request"
    add_check_constraint :resource_monitors,
      "refresh_error_code IS NULL OR (char_length(refresh_error_code) >= 1 AND char_length(refresh_error_code) <= 100)",
      name: "resource_monitors_refresh_error_code"
  end
end
