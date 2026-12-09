class AddWorkerIssueReports < ActiveRecord::Migration[8.1]
  def change
    change_column_null :task_attempts, :claim_id, true
    change_column_null :task_attempts, :lease_epoch, true
    change_column_null :task_attempts, :lease_token_digest, true
    add_column :task_attempts, :report_sequence, :integer, null: false, default: 0
    add_column :tasks, :request_id, :uuid
    add_column :task_attempts, :request_id, :uuid
    add_index :task_attempts, [ :task_id, :request_id ], unique: true
    add_check_constraint :publications, "state != 'published' OR pull_request_number IS NOT NULL", name: "published_pr_identity_required"
  end
end
