class GithubOauthAttempt < ApplicationRecord
  LIFETIME = 10.minutes
  SAFE_RETURN_PATHS = %w[/projects /integrations/github].freeze

  belongs_to :organization
  belongs_to :browser_session
  belongs_to :initiated_by, class_name: "User"

  encrypts :code_verifier

  validates :state_digest, presence: true, uniqueness: true
  validates :code_verifier, :return_to, :expires_at, presence: true
  validates :return_to, inclusion: { in: SAFE_RETURN_PATHS }

  def self.start!(organization:, browser_session:, initiated_by:, return_to:)
    state = SecureRandom.urlsafe_base64(32, false)
    verifier = SecureRandom.urlsafe_base64(48, false)
    attempt = create!(
      organization: organization,
      browser_session: browser_session,
      initiated_by: initiated_by,
      state_digest: digest(state),
      code_verifier: verifier,
      return_to: safe_return_to(return_to),
      expires_at: LIFETIME.from_now
    )

    [ attempt, state ]
  end

  def self.consume!(state:, organization:, browser_session:, initiated_by:)
    attempt = find_by(state_digest: digest(state))
    raise InvalidState unless attempt

    attempt.with_lock do
      valid = attempt.organization == organization &&
        attempt.browser_session == browser_session &&
        attempt.initiated_by == initiated_by &&
        attempt.consumed_at.nil? &&
        attempt.expires_at.future?
      raise InvalidState unless valid

      attempt.update!(consumed_at: Time.current)
    end
    attempt
  end

  def code_challenge
    Base64.urlsafe_encode64(Digest::SHA256.digest(code_verifier), padding: false)
  end

  def self.safe_return_to(value)
    SAFE_RETURN_PATHS.include?(value) ? value : "/projects"
  end

  def self.digest(state)
    Digest::SHA256.hexdigest(state.to_s)
  end

  class InvalidState < StandardError; end
end
