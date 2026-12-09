class CreateDurableTasksAndPublications < ActiveRecord::Migration[8.1]
  def change
    create_table :tasks do |t|
      t.references :project, null: false, foreign_key: true
      t.references :repository_binding, null: false, foreign_key: true
      t.references :resource_monitor, null: false, foreign_key: true, index: { unique: true }
      t.uuid :public_id, null: false
      t.string :status, null: false, default: "running"
      t.integer :attempt_count, null: false, default: 0
      t.integer :retry_count, null: false, default: 0
      t.integer :retry_limit, null: false, default: 3
      t.datetime :next_check_at
      t.string :summary, limit: 1000
      t.string :failure_code, limit: 64
      t.timestamps
    end
    add_index :tasks, :public_id, unique: true
    create_table :task_attempts do |t|
      t.references :task, null: false, foreign_key: true
      t.uuid :public_id, null: false
      t.uuid :run_id, null: false
      t.uuid :claim_id, null: false
      t.integer :lease_epoch, null: false
      t.string :lease_token_digest, null: false
      t.integer :number, null: false
      t.string :status, null: false, default: "running"
      t.jsonb :report_result
      t.string :report_digest
      t.string :summary, limit: 1000
      t.string :failure_code, limit: 64
      t.datetime :started_at, null: false
      t.datetime :finished_at
      t.timestamps
    end
    add_index :task_attempts, :public_id, unique: true
    add_index :task_attempts, [ :claim_id, :lease_epoch ], unique: true
    add_index :task_attempts, [ :task_id, :number ], unique: true
    create_table :publications do |t|
      t.references :project, null: false, foreign_key: true
      t.references :repository_binding, null: false, foreign_key: true
      t.references :task, null: false, foreign_key: true, index: { unique: true }
      t.references :resource_monitor, null: false, foreign_key: true
      t.integer :issue_number, null: false
      t.integer :pull_request_number
      t.uuid :public_id, null: false
      t.uuid :attempt_id, null: false
      t.string :marker, null: false
      t.string :branch, null: false
      t.string :base_ref, null: false
      t.string :expected_head, null: false
      t.string :head_sha, null: false
      t.string :state, null: false, default: "pending"
      t.string :issue_completion_state, null: false, default: "awaiting_merge"
      t.string :issue_completion_reason
      t.datetime :issue_completion_checked_at
      t.timestamps
    end
    add_index :publications, :public_id, unique: true
    add_index :publications, [ :repository_binding_id, :issue_number ], unique: true
    add_index :publications, [ :repository_binding_id, :pull_request_number ], unique: true
    remove_check_constraint :effect_intents, name: "effect_intents_issue_completion_state"
    remove_column :effect_intents, :issue_completion_state, :string
    remove_column :effect_intents, :issue_completion_reason, :string
    remove_column :effect_intents, :issue_completion_checked_at, :datetime
  end
end
