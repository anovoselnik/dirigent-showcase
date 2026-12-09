class CreateLegacyImportLedger < ActiveRecord::Migration[8.1]
  def change
    create_table :legacy_id_mappings do |t|
      t.string :legacy_table, null: false
      t.string :legacy_id, null: false
      t.string :target_type, null: false
      t.bigint :target_id, null: false
      t.timestamps
    end
    add_index :legacy_id_mappings, %i[legacy_table legacy_id], unique: true
    add_index :legacy_id_mappings, %i[target_type target_id]

    create_table :legacy_import_quarantines do |t|
      t.string :legacy_table, null: false
      t.string :legacy_id, null: false
      t.string :reason_code, null: false
      t.string :safe_detail, null: false
      t.string :source_fingerprint, null: false
      t.timestamps
    end
    add_index :legacy_import_quarantines, %i[legacy_table legacy_id], unique: true,
      name: "index_legacy_quarantines_on_table_and_id"
    add_check_constraint :legacy_import_quarantines,
      "char_length(reason_code) BETWEEN 1 AND 100 AND char_length(safe_detail) BETWEEN 1 AND 255",
      name: "legacy_import_quarantines_safe_bounds"
    add_check_constraint :legacy_import_quarantines,
      "source_fingerprint ~ '^[0-9a-f]{64}$'",
      name: "legacy_import_quarantines_fingerprint"

    create_table :legacy_history_entries do |t|
      t.references :organization, foreign_key: true
      t.references :project, foreign_key: true
      t.string :category, null: false
      t.string :outcome
      t.datetime :occurred_at
      t.jsonb :summary, null: false, default: {}
      t.timestamps
    end
    add_index :legacy_history_entries, %i[organization_id occurred_at]
    add_index :legacy_history_entries, %i[project_id occurred_at]
    add_check_constraint :legacy_history_entries,
      "category IN ('worker', 'worker_session', 'run', 'event', 'webhook_delivery', 'notification_delivery', 'project_credential')",
      name: "legacy_history_entries_category"
    add_check_constraint :legacy_history_entries,
      "jsonb_typeof(summary) = 'object'",
      name: "legacy_history_entries_summary_object"
  end
end
