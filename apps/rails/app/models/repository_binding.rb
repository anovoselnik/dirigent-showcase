class RepositoryBinding < ApplicationRecord
  belongs_to :organization
  belongs_to :project
  has_many :resource_monitors, dependent: :destroy

  scope :active, -> { where(archived: false, disabled: false) }

  before_validation :derive_normalized_full_name
  around_save :reserve_repository_writer!
  around_destroy :release_repository_writer!

  validates :provider, inclusion: { in: %w[github] }
  validates :provider_repository_id, :owner, :name, :full_name,
    :normalized_full_name, :default_branch, :html_url, presence: true
  validates :provider_installation_id, length: { in: 1..100 }, allow_nil: true
  validates :webhook_health, inclusion: { in: %w[pending healthy degraded] }
  validate :organization_matches_project

  def active?
    !archived? && !disabled?
  end

  private

  def reserve_repository_writer!
    locked = Project.find(project_id)
    locked.with_lock do
      yield
      locked.update_columns(writable_repository_id: locked.writable_repository_key(self))
    end
  end

  def release_repository_writer!
    locked = Project.find(project_id)
    locked.with_lock do
      yield
      locked.update_columns(writable_repository_id: nil)
    end
  end

  def derive_normalized_full_name
    self.normalized_full_name = full_name.to_s.strip.downcase
  end

  def organization_matches_project
    return if project.nil? || organization == project.organization

    errors.add(:organization, "must match the project organization")
  end
end
