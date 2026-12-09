class CreateNoopCommands < ActiveRecord::Migration[8.1]
  def change
    create_table :noop_commands do |t|
      t.references :organization_status, null: false, foreign_key: true
      t.string :state, null: false, default: "pending"
      t.integer :executions_count, null: false, default: 0
      t.datetime :completed_at
      t.timestamps
    end

    add_index :noop_commands, %i[state created_at]
    add_check_constraint :noop_commands,
      "state IN ('pending', 'completed')",
      name: "noop_commands_state"
    add_check_constraint :noop_commands,
      "executions_count BETWEEN 0 AND 1",
      name: "noop_commands_single_execution"
    add_check_constraint :noop_commands,
      "(state = 'pending' AND completed_at IS NULL AND executions_count = 0) OR " \
      "(state = 'completed' AND completed_at IS NOT NULL AND executions_count = 1)",
      name: "noop_commands_complete_state"
  end
end
