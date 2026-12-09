class FenceRepositoryPolling < ActiveRecord::Migration[8.1]
  def change
    change_table :repository_bindings, bulk: true do |t|
      t.uuid :poll_claim_token
      t.uuid :poll_cycle_token
      t.datetime :poll_cycle_started_at
    end
    add_column :resource_monitors, :last_seen_poll_cycle_token, :uuid
  end
end
