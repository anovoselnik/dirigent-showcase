class LegacyIdMapping < ApplicationRecord
  belongs_to :target, polymorphic: true

  validates :legacy_table, :legacy_id, presence: true
  validates :legacy_id, uniqueness: { scope: :legacy_table }
  validate :metadata_is_bounded_object

  private

  def metadata_is_bounded_object
    return if metadata.is_a?(Hash) && metadata.to_json.bytesize <= 4.kilobytes

    errors.add(:metadata, "must be a bounded object")
  end
end
