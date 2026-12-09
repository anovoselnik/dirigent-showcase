class GithubWebhookDelivery < ApplicationRecord
  has_many :repository_events, dependent: :destroy
  has_many :repository_event_fanouts, through: :repository_events

  validates :provider, inclusion: { in: %w[github] }
  validates :provider_delivery_id, :event_type, presence: true
  validates :provider_delivery_id, length: { maximum: 100 }
  validates :event_type, :action, length: { maximum: 100 }
  validates :provider_repository_id, length: { maximum: 100 }
  validates :repository_full_name, :ignored_reason, length: { maximum: 255 }
  validates :status, inclusion: { in: %w[processing accepted ignored] }
end
