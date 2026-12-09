# An attempt that only re-observes a task parked on a wait it cannot end itself,
# a human merge or an open prerequisite issue, records that wait. Such attempts
# do no work and do not spend the automatic attempt bound.
class RenameMergeWaitToRecheckWait < ActiveRecord::Migration[8.1]
  def change
    rename_column :task_attempts, :merge_wait, :recheck_wait
  end
end
