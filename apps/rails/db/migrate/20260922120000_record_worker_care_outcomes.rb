class RecordWorkerCareOutcomes < ActiveRecord::Migration[8.1]
  def up
    add_reference :notification_intents, :task, foreign_key: true
    add_column :tasks, :observed_head, :string
    add_column :tasks, :actions, :jsonb, null: false, default: []
    add_column :tasks, :outcome, :jsonb, null: false, default: {}
    allow_task_readiness
  end

  def down
    replace_payload_constraint("task_id IS NOT NULL", "FALSE")
    remove_column :tasks, :outcome
    remove_column :tasks, :actions
    remove_column :tasks, :observed_head
    remove_reference :notification_intents, :task, foreign_key: true
  end

  def allow_task_readiness
    replace_payload_constraint("reconciliation_id IS NOT NULL", "(reconciliation_id IS NOT NULL OR task_id IS NOT NULL)")
  end

  private

  def replace_payload_constraint(old, replacement)
    name = "notification_intents_kind_payload"
    previous = connection.check_constraints(:notification_intents).find { |constraint| constraint.name == name }.expression
    remove_check_constraint :notification_intents, name: name
    add_check_constraint :notification_intents, previous.gsub(old, replacement), name: name
  end
end
