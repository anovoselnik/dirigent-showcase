module Discord
  class Disconnect
    Result = Data.define(:provider_revoked, :error_code)
    Revocation = Data.define(:access_token, :started_at, :lock_version)

    def self.call(actor:, connection:, client: Discord.client)
      unless Membership.administrator?(user: actor, organization: connection.organization)
        raise ActiveRecord::RecordNotFound
      end

      revocation = connection.with_lock do
        connection.reload
        started_at = Time.current
        connection.update!(
          revoked_by: actor,
          revoked_at: started_at,
          revocation_attempted_at: started_at,
          revocation_error_code: nil
        )
        Revocation.new(
          access_token: connection.access_token,
          started_at: connection.revoked_at,
          lock_version: connection.lock_version
        )
      end

      provider_revoked = false
      error_code = nil
      begin
        if revocation.access_token.present?
          client.revoke_token(access_token: revocation.access_token)
          provider_revoked = true
        end
      rescue Error
        error_code = "discord_unavailable"
      ensure
        connection.with_lock do
          next unless connection.revoked_at == revocation.started_at &&
            connection.lock_version == revocation.lock_version

          connection.update!(
            access_token: nil,
            refresh_token: nil,
            provider_revoked_at: provider_revoked ? Time.current : nil,
            revocation_error_code: error_code
          )
        end
        Discord.directory.clear!
      end

      Result.new(provider_revoked: provider_revoked, error_code: error_code)
    end
  end
end
