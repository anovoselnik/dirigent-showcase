class LegacyImportQuarantine < ApplicationRecord
  validates :legacy_table, :legacy_id, :reason_code, :safe_detail, :source_fingerprint, presence: true
  validates :legacy_id, uniqueness: { scope: :legacy_table }
  validates :source_fingerprint, format: { with: /\A[0-9a-f]{64}\z/ }
end
