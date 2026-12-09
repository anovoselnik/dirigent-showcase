class RepositoryEvent < ApplicationRecord
  belongs_to :github_webhook_delivery, optional: true
  has_many :repository_event_fanouts, dependent: :destroy
  has_many :resource_monitors, through: :repository_event_fanouts

  validates :event_type, :resource_kind, presence: true
  validates :source, inclusion: { in: %w[webhook poll startup manual] }
  validates :resource_kind, inclusion: { in: %w[repository issue pull_request] }
end
