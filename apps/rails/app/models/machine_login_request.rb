# The device-code exchange behind `dirigent login`. The worker holds an
# unguessable device token; a signed-in user confirms the short code in the
# browser, and the next poll exchanges the confirmation for a machine login.
class MachineLoginRequest < ApplicationRecord
  TTL = 10.minutes
  # Seconds between device polls. Browser login tests shorten it so the worker
  # notices a confirmation promptly instead of waiting out production pacing.
  class_attribute :poll_interval, default: 3
  class Unavailable < StandardError; end

  belongs_to :confirmed_by, class_name: "User", optional: true

  validates :name, presence: true, length: { maximum: 100 }, format: { with: /\A[^[:cntrl:]]+\z/ }

  def self.start!(name:)
    token = SecureRandom.urlsafe_base64(32)
    request = create!(name: name.to_s.strip, device_token_digest: Digest::SHA256.hexdigest(token),
      code: SecureRandom.hex(6).upcase, expires_at: TTL.from_now)
    [ request, token ]
  end

  def self.for_token!(token)
    raise Unavailable unless token.is_a?(String) && token.bytesize.between?(32, 100)

    find_by(device_token_digest: Digest::SHA256.hexdigest(token)) || raise(Unavailable)
  end

  def self.awaiting_confirmation!(code)
    request = find_by(code: code.to_s.delete(" -").upcase)
    raise Unavailable unless request&.awaiting_confirmation?

    request
  end

  def available?
    expires_at.future? && consumed_at.nil? && cancelled_at.nil?
  end

  def awaiting_confirmation?
    available? && confirmed_by.nil?
  end

  def confirm!(actor:)
    raise Unavailable unless actor&.enabled?

    with_lock do
      raise Unavailable unless awaiting_confirmation?

      update!(confirmed_by: actor)
    end
  end

  def exchange!
    with_lock do
      raise Unavailable unless available?
      return { status: "slow_down" } if last_polled_at && last_polled_at > poll_interval.seconds.ago

      update!(last_polled_at: Time.current)
      return { status: "pending" } unless confirmed_by
      raise Unavailable unless confirmed_by.enabled?

      _, token = MachineLogin.issue!(user: confirmed_by, name: name)
      update!(consumed_at: Time.current)
      { status: "complete", machine_login: token }
    end
  end

  def cancel!
    with_lock { update!(cancelled_at: Time.current) if available? }
  end
end
