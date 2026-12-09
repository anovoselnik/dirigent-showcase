module Operations
  class Retention
    DEFAULT_HISTORY_DAYS = 30

    def self.sweep(at: Time.current, batch_size: 500)
      new(at: at, batch_size: batch_size).sweep
    end

    def initialize(at:, batch_size:)
      @at = at
      @batch_size = Integer(batch_size)
    end

    def sweep
      history_cutoff = retention_days(DEFAULT_HISTORY_DAYS).days.ago(at)

      {
        machine_login_requests: delete_in_batches(MachineLoginRequest.where(expires_at: ...at)),
        machine_logins: delete_in_batches(MachineLogin.where(revoked_at: ...history_cutoff)),
        worker_sessions: delete_in_batches(
          WorkerSession.where(run_id: nil, last_seen_at: ...history_cutoff)
        ),
        oauth_attempts: delete_in_batches(GithubOauthAttempt.where(expires_at: ...history_cutoff)) +
          delete_in_batches(DiscordOauthAttempt.where(expires_at: ...history_cutoff)),
        browser_sessions: delete_in_batches(
          BrowserSession.where("expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)", history_cutoff, history_cutoff)
        ),
        webhook_bodies: 0,
        notification_attempts: delete_in_batches(
          NotificationIntent.where(state: %w[delivered failed]).where(completed_at: ...history_cutoff)
        )
      }
    end

    private

    attr_reader :at, :batch_size

    def retention_days(default)
      Integer(ENV.fetch("OPERATIONAL_HISTORY_RETENTION_DAYS", default.to_s), 10).clamp(1, 3650)
    end

    def delete_in_batches(scope)
      scope.in_batches(of: batch_size).sum(&:delete_all)
    end
  end
end
