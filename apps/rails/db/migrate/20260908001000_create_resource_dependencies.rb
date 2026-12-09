class CreateResourceDependencies < ActiveRecord::Migration[8.1]
  def change
    add_column :projects, :dependency_links, :jsonb, default: [], null: false
    add_column :resource_monitors, :dependency_error, :string, limit: 300
    add_column :resource_monitors, :dependency_blocked_reason, :string, limit: 300
    add_column :resource_monitors, :dependency_state_digest, :string, limit: 64
    add_column :reconciliations, :dependency_snapshot, :jsonb, default: {}, null: false
    create_table :resource_dependencies do |t|
      t.references :project, null: false, foreign_key: { on_delete: :cascade }
      t.references :prerequisite, null: false, foreign_key: { to_table: :resource_monitors, on_delete: :cascade }
      t.references :dependent, null: false, foreign_key: { to_table: :resource_monitors, on_delete: :cascade }
      t.string :policy, null: false
      t.string :source, null: false
      t.timestamps
      t.index %i[project_id prerequisite_id dependent_id source], unique: true, name: "index_resource_dependencies_identity"
      t.check_constraint "prerequisite_id <> dependent_id", name: "resource_dependencies_distinct"
      t.check_constraint "policy IN ('succeeded', 'ready', 'merged')", name: "resource_dependencies_policy"
      t.check_constraint "source IN ('configured', 'repository')", name: "resource_dependencies_source"
    end
  end
end
