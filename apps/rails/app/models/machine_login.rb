# A user's sign-in for one machine, made with `dirigent login`. It has no
# expiry: it lasts until the user revokes it, or stops working while the user
# is disabled. Rails keeps only the token's digest.
class MachineLogin < ApplicationRecord
  TOKEN_PATTERN = /\Adgm_v1_[A-Za-z0-9_-]{43}\z/
  # Recording every request would write on each heartbeat; the browser shows
  # last use at this precision.
  LAST_USED_PRECISION = 1.minute

  belongs_to :user

  scope :active, -> { where(revoked_at: nil) }

  validates :token_digest, presence: true, uniqueness: true
  validates :name, presence: true, length: { maximum: 100 }

  def self.issue!(user:, name:)
    token = "dgm_v1_#{SecureRandom.urlsafe_base64(32)}"
    [ create!(user: user, name: name, token_digest: digest(token)), token ]
  end

  def self.authenticate(token)
    return unless token.is_a?(String) && TOKEN_PATTERN.match?(token)

    login = active.includes(:user).find_by(token_digest: digest(token))
    return unless login&.user&.enabled?

    login.record_use!
    login
  end

  def self.digest(token)
    Digest::SHA256.hexdigest(token)
  end

  # The organizations this login's user administers, which the worker may act for.
  def administered_organizations
    user.organizations.where(memberships: { role: "admin" }).order(:name, :id)
  end

  def record_use!
    now = Time.current
    update_column(:last_used_at, now) if last_used_at.nil? || last_used_at < LAST_USED_PRECISION.ago(now)
  end

  def revoke!
    update!(revoked_at: Time.current) unless revoked_at
  end
end
