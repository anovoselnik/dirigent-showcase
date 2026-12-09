class AddWorkerLifecycleTasks < ActiveRecord::Migration[8.0]
  def change
    add_column :worker_sessions, :execution_blocker, :string
    add_column :worker_sessions, :lifecycle_tasks, :jsonb, null: false, default: []
  end
end
