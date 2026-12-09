class RecordRepositoryAvailability < ActiveRecord::Migration[8.1]
  def change
    change_table :repository_bindings, bulk: true do |t|
      t.boolean :archived, null: false, default: false
      t.boolean :disabled, null: false, default: false
    end
  end
end
