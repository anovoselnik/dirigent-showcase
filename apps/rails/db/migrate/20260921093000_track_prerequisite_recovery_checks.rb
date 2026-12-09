class TrackPrerequisiteRecoveryChecks < ActiveRecord::Migration[8.1]
  def change
    add_column :resource_monitors, :prerequisite_recovery_checked_at, :datetime
  end
end
