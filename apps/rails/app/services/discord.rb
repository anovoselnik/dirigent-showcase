module Discord
  class << self
    attr_writer :client
  end

  Token = Data.define(
    :access_token,
    :refresh_token,
    :access_token_expires_at,
    :refresh_token_expires_at,
    :scopes
  )
  User = Data.define(:id, :username)
  Guild = Data.define(:id, :name)
  GuildPage = Data.define(:guilds, :next_after)
  Channel = Data.define(:id, :name, :type, :position)
  Message = Data.define(:id)

  class Error < StandardError
    attr_reader :code

    def initialize(code)
      @code = code
      super(code)
    end
  end

  class AuthenticationRequired < Error; end
  class PermissionDenied < Error; end
  class BotNotInstalled < Error; end
  class RateLimited < Error
    attr_reader :retry_after

    def initialize(code, retry_after: nil)
      @retry_after = retry_after
      super(code)
    end
  end
  class Unavailable < Error; end
  class TransportFailure < Unavailable; end
  class AmbiguousDelivery < Unavailable; end

  DeliveryFailure = Data.define(:code, :message)
  DELIVERY_FAILURES = [
    [ AuthenticationRequired, DeliveryFailure.new(
      code: "reconnect_required",
      message: "Reconnect Discord before testing this target."
    ) ],
    [ BotNotInstalled, DeliveryFailure.new(
      code: "missing_bot",
      message: "Install the Dirigent bot in this Discord server before testing."
    ) ],
    [ PermissionDenied, DeliveryFailure.new(
      code: "missing_permission",
      message: "The Dirigent bot cannot send messages to this Discord channel."
    ) ],
    [ RateLimited, DeliveryFailure.new(
      code: "rate_limited",
      message: "Discord is rate limiting deliveries. Try again later."
    ) ],
    [ Unavailable, DeliveryFailure.new(
      code: "temporary_failure",
      message: "Discord is temporarily unavailable. Try again later."
    ) ]
  ].freeze

  def self.delivery_failure(error)
    DELIVERY_FAILURES.find { |error_class, _failure| error.is_a?(error_class) }&.last ||
      DELIVERY_FAILURES.last.last
  end

  def self.delivery_failure_codes
    DELIVERY_FAILURES.map { |_error_class, failure| failure.code }
  end

  def self.delivery_failure_message(code)
    DELIVERY_FAILURES.filter_map { |_error_class, failure| failure.message if failure.code == code }.first
  end

  def self.client
    @client ||= Client.new
  end

  def self.directory
    @directory ||= Directory.new
  end

  def self.reset_client!
    @client = nil
    @directory = nil
  end
end
