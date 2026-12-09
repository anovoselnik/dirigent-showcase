class TrackExecutionHandoffs < ActiveRecord::Migration[8.0]
  def change
    add_column :worker_sessions, :transfer_started_at, :datetime
    add_column :worker_sessions, :transfer_error, :string
    add_column :worker_sessions, :transfer_verified_at, :datetime
    create_table :controller_tokens do |t|
      t.references :worker_session, null: false, foreign_key: { on_delete: :cascade }
      t.text :token
      t.datetime :expires_at
      t.datetime :revoked_at
      t.timestamps
    end
  end
end
