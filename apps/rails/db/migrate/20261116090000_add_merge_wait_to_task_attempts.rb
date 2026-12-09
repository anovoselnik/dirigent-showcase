# An attempt that only re-observes a task parked on a human merge records the
# wait it observed. Such attempts do no work and do not spend the automatic
# attempt bound.
class AddMergeWaitToTaskAttempts < ActiveRecord::Migration[8.1]
  def change
    add_column :task_attempts, :merge_wait, :string, limit: 120
  end
end
