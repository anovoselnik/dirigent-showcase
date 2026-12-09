class NotificationIntent < ApplicationRecord
  include BroadcastsProjectOperations

  WORKFLOW_KINDS = %w[merge_ready terminal_failure].freeze
  STATES = %w[pending delivering retrying delivered failed ambiguous].freeze
  FAILURE_CODES = (Discord.delivery_failure_codes + %w[ambiguous_result missing_target]).freeze

  belongs_to :organization
  belongs_to :project
  belongs_to :discord_notification_target, optional: true
  belongs_to :initiated_by, class_name: "User", optional: true
  belongs_to :task, optional: true

  before_validation :assign_public_id, on: :create

  validates :public_id, :content_digest, presence: true
  validates :destination_channel_id, :discord_notification_target, presence: true,
    unless: :without_destination?
  validates :public_id, uniqueness: true
  validates :kind, inclusion: { in: [ "test", *WORKFLOW_KINDS ] }
  validates :state, inclusion: { in: STATES }
  validates :failure_code, inclusion: { in: FAILURE_CODES }, allow_nil: true
  validates :destination_channel_id, :provider_message_id, length: { maximum: 100 }
  validates :provider_thread_id, length: { maximum: 100 }, allow_nil: true
  validates :destination_thread_id, length: { maximum: 100 }, allow_nil: true
  validates :provider_nonce, length: { in: 1..25 }, allow_nil: true
  validates :content_digest, length: { is: 64 }
  validates :attempt_count, numericality: { only_integer: true, in: 0..10 }
  validates :resource_number, numericality: { only_integer: true, greater_than: 0 }, allow_nil: true
  validate :message_payload_is_object
  validate :workflow_identity
  validate :tenant_ownership

  def pending?
    state == "pending"
  end

  def self.delivery_attempt_limit
    Rails.configuration.x.notification_attempt_limit
  end

  def handoff_state
    return state unless WORKFLOW_KINDS.include?(kind)
    return "retrying" if state.in?(%w[pending delivering])

    state
  end

  private

  def assign_public_id
    self.public_id ||= SecureRandom.uuid
  end

  def tenant_ownership
    return unless organization && project && discord_notification_target
    return if project.organization == organization &&
      discord_notification_target.organization == organization &&
      discord_notification_target.project == project

    errors.add(:organization, "must own the project and notification target")
  end

  def workflow_identity
    return unless WORKFLOW_KINDS.include?(kind)
    required = [ task, resource_kind, resource_number, head_sha, workflow_fingerprint,
      evidence_version, provider_nonce ]
    errors.add(:base, "notification identity is incomplete") if required.any?(&:blank?)
    errors.add(:resource_kind, "must be pull_request") if kind == "merge_ready" && resource_kind != "pull_request"
    errors.add(:head_sha, "must be a lowercase Git commit SHA") unless head_sha.to_s.match?(/\A[0-9a-f]{40,64}\z/)
    errors.add(:workflow_fingerprint, "is too long") if workflow_fingerprint.to_s.length > 255
    errors.add(:evidence_version, "is too long") if evidence_version.to_s.length > 64
  end

  def message_payload_is_object
    errors.add(:message_payload, "must be an object") unless message_payload.is_a?(Hash)
  end

  def without_destination?
    WORKFLOW_KINDS.include?(kind) && state == "failed" && failure_code == "missing_target"
  end
end
