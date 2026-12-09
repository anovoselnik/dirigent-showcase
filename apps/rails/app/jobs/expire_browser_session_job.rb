class ExpireBrowserSessionJob < ApplicationJob
  queue_as :default

  def perform(browser_session_id, at: Time.current)
    browser_session = BrowserSession.find_by(id: browser_session_id)
    return unless browser_session

    browser_session.with_lock do
      browser_session.revoke! if !browser_session.revoked? && browser_session.expires_at <= at
    end
  end
end
