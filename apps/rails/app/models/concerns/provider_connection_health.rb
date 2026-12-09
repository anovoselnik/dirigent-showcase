module ProviderConnectionHealth
  extend ActiveSupport::Concern

  def integration_health_state(at: Time.current)
    return :disconnected if revoked_at.present?
    return :reconnect_required if invalidated_at.present? || access_token.blank?
    return :connected unless access_token_expires_at && access_token_expires_at <= at
    return :reconnect_required if refresh_token.blank?
    return :reconnect_required if refresh_token_expires_at && refresh_token_expires_at <= at

    :connected
  end
end
