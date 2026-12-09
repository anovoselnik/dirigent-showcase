# The public marketing origin that serves the landing page next to the app
# origin. Its www host redirects to the apex, and every other path on the
# marketing host redirects to the app origin before Rails reads or writes a
# cookie, so sign-in, OAuth and live connections stay on the app origin alone.
class MarketingHost
  PATHS = %w[/ /privacy /waitlist /robots.txt /sitemap.xml /favicon.svg /up /ready].freeze
  PATH_PREFIXES = %w[/assets/ /fonts/].freeze

  attr_reader :origin, :app_origin, :hosts

  def self.parse(value, app_origin:)
    new(BrowserOrigin.parse(value, name: "MARKETING_ORIGIN"), app_origin)
  end

  def initialize(origin, app_origin)
    @origin = origin
    @app_origin = app_origin
    @hosts = [ origin.host, "www.#{origin.host}" ].freeze
    raise ArgumentError, "MARKETING_ORIGIN must use a different host than APP_ORIGIN" if hosts.include?(app_origin.host)
  end

  def marketing_path?(path)
    PATHS.include?(path) || PATH_PREFIXES.any? { |prefix| path.start_with?(prefix) }
  end

  class Redirect
    def initialize(app, marketing_host)
      @app = app
      @marketing_host = marketing_host
    end

    def call(env)
      request = ActionDispatch::Request.new(env)
      apex, www = @marketing_host.hosts
      case request.host.to_s.downcase
      when www
        redirect(@marketing_host.origin, request, 301)
      when apex
        return @app.call(env) if @marketing_host.marketing_path?(request.path)

        # 308 keeps the method of a non-GET request that reached the wrong host.
        redirect(@marketing_host.app_origin, request, request.get? || request.head? ? 301 : 308)
      else
        @app.call(env)
      end
    end

    private

    def redirect(origin, request, status)
      [ status, { "location" => "#{origin.origin}#{request.fullpath}", "content-type" => "text/html; charset=utf-8",
        "content-length" => "0" }, [] ]
    end
  end
end
