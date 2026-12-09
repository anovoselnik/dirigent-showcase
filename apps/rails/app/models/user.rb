class User < ApplicationRecord
  DUMMY_PASSWORD_DIGEST = "$2a$12$tAo/1bxdwoTMQ3H4zCU5T.4/cA4aOhwjTrYEZRPemRKQ8iU3aV1sm"

  has_secure_password

  has_many :memberships, dependent: :destroy
  has_many :organizations, through: :memberships
  has_many :browser_sessions, dependent: :destroy
  has_many :machine_logins, dependent: :destroy
  has_many :machine_login_requests, foreign_key: :confirmed_by_id, dependent: :destroy

  normalizes :email_address, with: ->(email) { email.strip.downcase }

  validates :email_address, presence: true, uniqueness: { case_sensitive: false }

  after_update_commit :revoke_browser_sessions, if: :became_disabled?

  def enabled?
    disabled_at.nil?
  end

  def self.authenticate_for_session(email_address:, password:)
    user = find_by(email_address: email_address)
    digest = user&.password_digest || DUMMY_PASSWORD_DIGEST
    password_matches = BCrypt::Password.new(digest).is_password?(password)

    user if password_matches
  end

  private

  def became_disabled?
    saved_change_to_disabled_at? && disabled_at.present?
  end

  def revoke_browser_sessions
    browser_sessions.active.find_each(&:revoke!)
  end
end
