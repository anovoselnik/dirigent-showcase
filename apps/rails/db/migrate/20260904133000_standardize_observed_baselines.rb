class StandardizeObservedBaselines < ActiveRecord::Migration[8.1]
  def change
    rename_column :repository_events, :observation_key, :observed_baseline
    remove_check_constraint :repository_events, name: "repository_events_observation_key_bounds"
    add_check_constraint :repository_events,
      "observed_baseline IS NULL OR char_length(observed_baseline) BETWEEN 1 AND 255",
      name: "repository_events_observed_baseline_bounds"

    rename_column :resource_monitors, :observation_key, :observed_baseline
    remove_check_constraint :resource_monitors, name: "resource_monitors_observation_key_bounds"
    add_check_constraint :resource_monitors,
      "observed_baseline IS NULL OR char_length(observed_baseline) BETWEEN 1 AND 255",
      name: "resource_monitors_observed_baseline_bounds"
  end
end
