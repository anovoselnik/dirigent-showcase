class BrowserSession < ApplicationRecord
  COOKIE_NAME = "dirigent_session"
  LIFETIME = 30.days

  belongs_to :organization
  belongs_to :user

  scope :active, -> { where(revoked_at: nil).where(expires_at: Time.current..) }

  validates :token_digest, presence: true, uniqueness: true
  validates :last_used_at, :expires_at, presence: true

  after_update_commit :disconnect_live_connections, if: :saved_change_to_revoked_at?

  def self.issue!(user:, organization:)
    token = SecureRandom.urlsafe_base64(32)
    session = create!(
      user: user,
      organization: organization,
      token_digest: digest(token),
      expires_at: LIFETIME.from_now,
      last_used_at: Time.current
    )
    ExpireBrowserSessionJob.set(wait_until: session.expires_at).perform_later(session.id)
    [ session, token ]
  end

  def self.authenticate(token)
    return if token.blank?

    authorized(active.includes(:user).find_by(token_digest: digest(token)))
  end

  def self.authorized_by_id(id)
    authorized(active.includes(:user).find_by(id: id))
  end

  def self.authorized(session)
    return unless session&.user&.enabled?
    return unless Membership.exists?(user: session.user, organization: session.organization)

    session
  end
  private_class_method :authorized

  def self.digest(token)
    Digest::SHA256.hexdigest(token)
  end

  def revoke!
    update!(revoked_at: Time.current)
  end

  def revoked?
    revoked_at.present?
  end

  def disconnect_live_connection!
    ActionCable.server.remote_connections.where(browser_session_id: id).disconnect
  end

  private

  def disconnect_live_connections
    disconnect_live_connection!
  end
end
