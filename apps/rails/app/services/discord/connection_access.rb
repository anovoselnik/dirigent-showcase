module Discord
  class ConnectionAccess
    REFRESH_LEEWAY = 1.minute

    def self.call(connection:, client: Discord.client)
      raise AuthenticationRequired, "discord_reconnect_required" unless connection

      authentication_error = nil
      access_token = connection.with_lock do
        connection.reload
        unless connection.usable?
          authentication_error = AuthenticationRequired.new("discord_reconnect_required")
          next
        end

        unless refresh_required?(connection)
          next connection.access_token
        end

        if connection.refresh_token.blank? || connection.refresh_token_expires_at&.past?
          invalidate!(connection, "discord_refresh_unavailable")
          authentication_error = AuthenticationRequired.new("discord_reconnect_required")
          next
        end

        begin
          refreshed = client.refresh_token(refresh_token: connection.refresh_token)
          connection.update!(
            access_token: refreshed.access_token,
            refresh_token: refreshed.refresh_token.presence || connection.refresh_token,
            access_token_expires_at: refreshed.access_token_expires_at,
            refresh_token_expires_at: refreshed.refresh_token_expires_at || connection.refresh_token_expires_at,
            scopes: refreshed.scopes.presence || connection.scopes,
            last_error_code: nil
          )
          connection.access_token
        rescue AuthenticationRequired => error
          invalidate!(connection, error.code)
          authentication_error = AuthenticationRequired.new("discord_reconnect_required")
          nil
        end
      end

      raise authentication_error if authentication_error

      access_token
    end

    def self.refresh_required?(connection)
      connection.access_token_expires_at.present? &&
        connection.access_token_expires_at <= REFRESH_LEEWAY.from_now
    end
    private_class_method :refresh_required?

    def self.invalidate!(connection, error_code)
      connection.update!(invalidated_at: Time.current, last_error_code: error_code)
    end
    private_class_method :invalidate!
  end
end
