class Membership < ApplicationRecord
  belongs_to :organization
  belongs_to :user

  validates :role, inclusion: { in: %w[admin member] }
  validates :user_id, uniqueness: { scope: :organization_id }

  after_destroy_commit :revoke_browser_sessions
  after_update_commit :disconnect_live_connections, if: :saved_change_to_role?

  def self.administrator?(user:, organization:)
    exists?(user: user, organization: organization, role: "admin")
  end

  def admin?
    role == "admin"
  end

  private

  def revoke_browser_sessions
    BrowserSession.where(user_id: user_id, organization_id: organization_id).find_each do |browser_session|
      browser_session.revoke! unless browser_session.revoked?
    end
  end

  def disconnect_live_connections
    BrowserSession.active.where(user_id: user_id, organization_id: organization_id).find_each do |browser_session|
      browser_session.disconnect_live_connection!
    end
  end
end
