class DiscordPullRequestThread < ApplicationRecord
  belongs_to :organization
  belongs_to :project
  belongs_to :discord_notification_target

  validates :pull_request_number, numericality: { only_integer: true, greater_than: 0 }
  validates :channel_id, :thread_channel_id, :anchor_message_id, presence: true, length: { maximum: 100 }
  validates :pull_request_number, uniqueness: { scope: :project_id }
  validate :tenant_ownership

  private

  def tenant_ownership
    return unless organization && project && discord_notification_target
    return if project.organization == organization &&
      discord_notification_target.organization == organization &&
      discord_notification_target.project == project

    errors.add(:organization, "must own the project and notification target")
  end
end
