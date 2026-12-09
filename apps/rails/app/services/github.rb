module Github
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
  InstallationToken = Data.define(:access_token, :expires_at, :permissions, :repository_id)
  User = Data.define(:id, :login)
  Repository = Data.define(
    :id,
    :node_id,
    :owner,
    :name,
    :full_name,
    :default_branch,
    :private,
    :archived,
    :disabled,
    :html_url
  )
  RepositoryPage = Data.define(:repositories, :page, :next_page, :previous_page)

  class Error < StandardError
    attr_reader :code

    def initialize(code)
      @code = code
      super(code)
    end
  end

  class AuthenticationRequired < Error; end
  class PermissionDenied < Error; end
  class RateLimited < Error
    attr_reader :retry_at

    def initialize(code, retry_at: nil)
      @retry_at = retry_at
      super(code)
    end
  end
  class Unavailable < Error; end

  # GitHub answered and refused the request. Repeating it cannot succeed until
  # someone changes what GitHub objected to, so it is never retried as an outage.
  class Rejected < Error
    REASON_LIMIT = 200

    attr_reader :status, :reason

    def initialize(code, status:, reason: nil)
      @status = status
      @reason = reason
      super(code)
    end

    def summary
      "GitHub rejected the request (HTTP #{status}): #{reason.presence || 'no reason given'}"
    end
  end
  class RepositoryUnavailable < Error; end

  def self.client
    @client ||= Client.new
  end

  def self.reset_client!
    @client = nil
  end
end
