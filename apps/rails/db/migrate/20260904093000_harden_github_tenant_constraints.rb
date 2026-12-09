class HardenGithubTenantConstraints < ActiveRecord::Migration[8.1]
  def change
    add_index :browser_sessions,
      [ :organization_id, :id, :user_id ],
      unique: true,
      name: "index_browser_sessions_on_org_id_user",
      if_not_exists: true
    add_foreign_key :github_oauth_attempts,
      :browser_sessions,
      column: [ :organization_id, :browser_session_id, :initiated_by_id ],
      primary_key: [ :organization_id, :id, :user_id ],
      name: "github_oauth_attempts_session_organization_user_fk",
      if_not_exists: true
    add_check_constraint :repository_bindings,
      "normalized_full_name = lower(btrim(full_name))",
      name: "repository_bindings_normalized_full_name",
      if_not_exists: true
  end
end
