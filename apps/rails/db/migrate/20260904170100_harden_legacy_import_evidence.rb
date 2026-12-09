class HardenLegacyImportEvidence < ActiveRecord::Migration[8.1]
  def change
    add_column :legacy_id_mappings, :metadata, :jsonb, null: false, default: {}
    add_check_constraint :legacy_id_mappings,
      "jsonb_typeof(metadata) = 'object' AND octet_length(metadata::text) <= 4096",
      name: "legacy_id_mappings_metadata_bounds"

    change_column_null :legacy_history_entries, :organization_id, false
    add_foreign_key :legacy_history_entries,
      :projects,
      column: %i[organization_id project_id],
      primary_key: %i[organization_id id],
      name: "legacy_history_project_organization_fk"
    add_check_constraint :legacy_history_entries,
      "octet_length(summary::text) <= 8192",
      name: "legacy_history_entries_summary_bounds"
    add_check_constraint :legacy_history_entries,
      "char_length(outcome) <= 100",
      name: "legacy_history_entries_outcome_bounds"
  end
end
