class ControllerToken < ApplicationRecord
  belongs_to :worker_session
  encrypts :token

  # No issuance request outlives its transport timeouts by this much. A row
  # still without a token after it belongs to a process that died mid-issuance
  # and never returned that token to the run.
  ISSUANCE_WINDOW = 5.minutes

  def ended?
    revoked_at.present? || expires_at.present? && expires_at <= Time.current || abandoned?
  end

  def abandoned?
    token.blank? && revoked_at.nil? && created_at <= ISSUANCE_WINDOW.ago
  end
end
