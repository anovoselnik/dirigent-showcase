class CreateMachineLogins < ActiveRecord::Migration[8.1]
  def change
    create_table :machine_logins do |t|
      t.references :user, null: false, foreign_key: true
      t.string :token_digest, null: false
      t.string :name, null: false
      t.datetime :last_used_at
      t.datetime :revoked_at
      t.timestamps
    end
    add_index :machine_logins, :token_digest, unique: true

    create_table :machine_login_requests do |t|
      t.string :device_token_digest, null: false
      t.string :code, null: false
      t.string :name, null: false
      t.references :confirmed_by, foreign_key: { to_table: :users }
      t.datetime :expires_at, null: false
      t.datetime :consumed_at
      t.datetime :cancelled_at
      t.datetime :last_polled_at
      t.timestamps
    end
    add_index :machine_login_requests, :device_token_digest, unique: true
    add_index :machine_login_requests, :code, unique: true
    add_index :machine_login_requests, :expires_at
  end
end
