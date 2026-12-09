class DiscordNotificationTarget < ApplicationRecord
  belongs_to :organization
  belongs_to :project
  belongs_to :discord_connection
  has_many :discord_pull_request_threads, dependent: :destroy

  validates :project_id, uniqueness: true
  validates :guild_id, :guild_name, :channel_id, :channel_name, :connected_account_id, presence: true
  validates :guild_id, :channel_id, length: { maximum: 100 }
  validates :guild_name, :channel_name, :connected_account_id, length: { maximum: 100 }
  validate :tenant_ownership

  def self.configure!(project:, connection:, guild:, channel:)
    project.with_lock do
      target = find_or_initialize_by(project: project)
      target.assign_attributes(
        organization: project.organization,
        discord_connection: connection,
        guild_id: guild.id,
        guild_name: guild.name,
        channel_id: channel.id,
        channel_name: channel.name,
        connected_account_id: connection.account_id
      )
      target.save!
      target
    end
  end

  private

  def tenant_ownership
    return unless organization && project && discord_connection
    return if project.organization == organization && discord_connection.organization == organization

    errors.add(:organization, "must own the project and Discord connection")
  end
end
