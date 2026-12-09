class CreateIdentityAndStatus < ActiveRecord::Migration[8.1]
  def change
    create_table :organizations do |t|
      t.string :name, null: false
      t.string :slug, null: false
      t.timestamps
    end
    add_index :organizations, :slug, unique: true

    create_table :users do |t|
      t.string :email_address, null: false
      t.string :password_digest, null: false
      t.datetime :disabled_at
      t.timestamps
    end
    add_index :users, "lower(email_address)", unique: true, name: "index_users_on_lower_email_address"

    create_table :memberships do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :user, null: false, foreign_key: true
      t.string :role, null: false
      t.timestamps
    end
    add_index :memberships, %i[organization_id user_id], unique: true
    add_check_constraint :memberships, "role IN ('admin', 'member')", name: "memberships_role"

    create_table :browser_sessions do |t|
      t.references :organization, null: false, foreign_key: true
      t.references :user, null: false, foreign_key: true
      t.string :token_digest, null: false
      t.datetime :expires_at, null: false
      t.datetime :revoked_at
      t.datetime :last_used_at, null: false
      t.timestamps
    end
    add_index :browser_sessions, :token_digest, unique: true
    add_index :browser_sessions, %i[user_id expires_at]
    add_check_constraint :browser_sessions, "expires_at > created_at", name: "browser_sessions_positive_lifetime"

    create_table :organization_statuses do |t|
      t.references :organization, null: false, foreign_key: true, index: { unique: true }
      t.string :state, null: false
      t.string :detail, null: false
      t.timestamps
    end
    add_check_constraint :organization_statuses, "state IN ('idle', 'ready')", name: "organization_statuses_state"
  end
end
