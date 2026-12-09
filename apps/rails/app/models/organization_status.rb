class OrganizationStatus < ApplicationRecord
  belongs_to :organization

  validates :state, inclusion: { in: %w[idle ready] }
  validates :detail, presence: true, length: { maximum: 200 }

  after_update_commit -> { broadcast_replace_to [ organization, :status ] }
end
