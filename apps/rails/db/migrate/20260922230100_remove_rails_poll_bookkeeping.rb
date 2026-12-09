class RemoveRailsPollBookkeeping < ActiveRecord::Migration[8.1]
  def change
    %w[monitoring_attempt_bounds monitoring_error_bounds monitoring_state poll_page_bounds poll_resource_kind rate_limit_remaining].each do |name|
      remove_check_constraint :repository_bindings, name: "repository_bindings_#{name}"
    end
    remove_columns :repository_bindings, :monitoring_state, :monitoring_error_code, :monitoring_attempt_count, :last_polled_at, :next_poll_at, :rate_limit_remaining, :rate_limit_reset_at, :poll_started_at, :poll_resource_kind, :poll_page, :poll_claim_token, :poll_cycle_token, :poll_cycle_started_at, :poll_follow_up_required
    remove_check_constraint :resource_monitors, name: "resource_monitors_generation_order"
    remove_column :resource_monitors, :woken_generation
    add_check_constraint :resource_monitors, "requested_generation >= 0 AND processed_generation >= 0 AND processed_generation <= requested_generation", name: "resource_monitors_generation_order"
  end
end
