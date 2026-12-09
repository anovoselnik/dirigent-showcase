class LegacyHistoryEntry < ApplicationRecord
  belongs_to :organization
  belongs_to :project, optional: true

  validates :category, inclusion: {
    in: %w[worker worker_session run event webhook_delivery notification_delivery project_credential]
  }
  validates :outcome, length: { maximum: 100 }, allow_nil: true
  validate :summary_is_object
  validate :summary_is_bounded
  validate :project_belongs_to_organization

  private

  def summary_is_object
    errors.add(:summary, "must be an object") unless summary.is_a?(Hash)
  end

  def summary_is_bounded
    errors.add(:summary, "is too large") if summary.to_json.bytesize > 8.kilobytes
  end

  def project_belongs_to_organization
    return unless project && organization
    return if project.organization == organization

    errors.add(:organization, "must own the project")
  end
end
