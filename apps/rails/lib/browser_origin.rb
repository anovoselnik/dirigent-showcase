require "uri"

# A bare HTTPS origin. APP_ORIGIN is the one origin that serves every signed-in
# page, asset, form and live connection; MARKETING_ORIGIN only adds the public
# landing page. There is no separate browser client, so cross-origin access is
# never configured.
class BrowserOrigin
  attr_reader :origin, :host

  def self.parse(value, name: "APP_ORIGIN")
    uri = URI.parse(value.to_s)
    unless uri.is_a?(URI::HTTPS) && !uri.host.to_s.empty? && uri.userinfo.nil? &&
        [ "", "/" ].include?(uri.path) && uri.query.nil? && uri.fragment.nil?
      raise ArgumentError, "#{name} must be a bare https:// origin"
    end

    new(uri)
  rescue URI::InvalidURIError
    raise ArgumentError, "#{name} must be a bare https:// origin"
  end

  def initialize(uri)
    @host = uri.host.downcase
    @origin = uri.port == uri.default_port ? "https://#{@host}" : "https://#{@host}:#{uri.port}"
  end
end
