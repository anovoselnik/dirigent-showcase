class Task < ApplicationRecord
  include BroadcastsProjectOperations

  STATUSES = %w[running deferred interrupted completed blocked].freeze
  belongs_to :project
  belongs_to :repository_binding
  belongs_to :resource_monitor
  has_many :task_attempts, dependent: :destroy
  has_many :notification_intents, dependent: :destroy
  has_one :publication, dependent: :destroy

  # Worker readiness is current until a newer repository hint for the PR is
  # recorded; that hint's fresh care pass decides again. Keep both forms aligned.
  scope :merge_ready, -> {
    joins(:resource_monitor).where(status: "deferred").where("tasks.outcome->'merge_readiness'->>'decision' = 'ready'")
      .where("resource_monitors.event_cursor <= resource_monitors.consumed_event_cursor")
  }

  def readiness_reported?
    status == "deferred" && outcome&.dig("merge_readiness", "decision") == "ready"
  end

  def merge_ready?
    readiness_reported? && resource_monitor.event_cursor <= resource_monitor.consumed_event_cursor
  end
  def linked_publication
    publication || Publications.for_monitor(project: project, monitor: resource_monitor)
  end

  validates :public_id, presence: true, uniqueness: true
  validates :status, inclusion: { in: STATUSES }
  validates :retry_count, numericality: { only_integer: true, in: 0..10 }
  validates :retry_limit, numericality: { only_integer: true, in: 1..10 }
  validates :summary, length: { maximum: 1000 }
end
