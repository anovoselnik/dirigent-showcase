class CreateGithubOauthAttempts < ActiveRecord::Migration[8.1]
  def change
    create_table :github_oauth_attempts do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :browser_session, null: false, foreign_key: true
      t.references :initiated_by, null: false, foreign_key: { to_table: :users }
      t.string :state_digest, null: false
      t.text :code_verifier, null: false
      t.string :return_to, null: false
      t.datetime :expires_at, null: false
      t.datetime :consumed_at
      t.timestamps
    end

    add_index :github_oauth_attempts, :state_digest, unique: true
    add_index :github_oauth_attempts, [ :browser_session_id, :expires_at ]
    add_check_constraint :github_oauth_attempts,
      "expires_at > created_at",
      name: "github_oauth_attempts_positive_lifetime"
  end
end
