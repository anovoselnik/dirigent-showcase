class CreateProjectsAndRepositoryBindings < ActiveRecord::Migration[8.1]
  def change
    create_table :projects do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :created_by, null: false, foreign_key: { to_table: :users }
      t.string :name, null: false
      t.timestamps
    end
    add_index :projects, [ :organization_id, :id ], unique: true

    create_table :repository_bindings do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :project, null: false, foreign_key: true, index: { unique: true }
      t.string :provider, null: false, default: "github"
      t.string :provider_repository_id, null: false
      t.string :provider_node_id
      t.string :owner, null: false
      t.string :name, null: false
      t.string :full_name, null: false
      t.string :normalized_full_name, null: false
      t.string :default_branch, null: false
      t.boolean :private, null: false
      t.string :html_url, null: false
      t.timestamps
    end

    add_index :repository_bindings,
      [ :organization_id, :provider, :provider_repository_id ],
      unique: true,
      name: "index_repository_bindings_on_org_provider_repository"
    add_index :repository_bindings,
      [ :organization_id, :provider, :normalized_full_name ],
      unique: true,
      name: "index_repository_bindings_on_org_provider_full_name"
    add_foreign_key :repository_bindings,
      :projects,
      column: [ :organization_id, :project_id ],
      primary_key: [ :organization_id, :id ],
      name: "repository_bindings_project_organization_fk"
    add_check_constraint :repository_bindings,
      "provider = 'github'",
      name: "repository_bindings_github_provider"
  end
end
