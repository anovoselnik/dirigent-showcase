class SweepExpiredBrowserSessionsJob < ApplicationJob
  queue_as :default

  BATCH_SIZE = 100

  def perform(at: Time.current)
    BrowserSession.where(revoked_at: nil, expires_at: ..at).order(:expires_at, :id).limit(BATCH_SIZE).each do |session|
      ExpireBrowserSessionJob.perform_later(session.id, at: at)
    end
  end
end
