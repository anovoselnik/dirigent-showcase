class ResourceMonitor < ApplicationRecord
  has_one :task, dependent: :destroy
  has_many :publications, dependent: :destroy
  belongs_to :organization
  belongs_to :project
  belongs_to :repository_binding
  has_many :repository_event_fanouts, dependent: :destroy
  has_many :repository_events, through: :repository_event_fanouts

  validates :resource_kind, inclusion: { in: %w[repository issue pull_request] }
end
