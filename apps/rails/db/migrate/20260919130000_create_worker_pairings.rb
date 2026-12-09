class CreateWorkerPairings < ActiveRecord::Migration[8.1]
  def change
    create_table :worker_pairings do |t|
      t.string :device_token_digest, null: false
      t.string :code, null: false
      t.string :repository, null: false
      t.bigint :requested_project_id
      t.references :project, foreign_key: true
      t.references :confirmed_by, foreign_key: { to_table: :users }
      t.datetime :expires_at, null: false
      t.datetime :consumed_at
      t.datetime :cancelled_at
      t.datetime :last_polled_at
      t.timestamps
    end
    add_index :worker_pairings, :device_token_digest, unique: true
    add_index :worker_pairings, :code, unique: true
    add_index :worker_pairings, :expires_at
  end
end
