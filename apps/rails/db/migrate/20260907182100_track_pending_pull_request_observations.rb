class TrackPendingPullRequestObservations < ActiveRecord::Migration[8.1]
  def change
    add_column :resource_monitors, :observation_pending, :boolean, null: false, default: false
  end
end
