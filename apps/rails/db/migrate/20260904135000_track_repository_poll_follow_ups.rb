class TrackRepositoryPollFollowUps < ActiveRecord::Migration[8.1]
  def change
    add_column :repository_bindings, :poll_follow_up_required, :boolean, null: false, default: false
  end
end
