require "test_helper"
require "open3"

class MarketingHostFlowTest < ActionDispatch::IntegrationTest
  MARKETING_HOST = "getdirigent.com".freeze
  APP_ORIGIN = "https://dirigent.zmile.hr".freeze

  setup do
    @organization, @user, = create_foundation_records
    https!
  end

  test "production authorizes the app and marketing hosts and redirects only after HTTPS" do
    output, status = Open3.capture2e(
      {
        "RAILS_ENV" => "production",
        "SECRET_KEY_BASE_DUMMY" => "1",
        "APP_ORIGIN" => "https://app.example.test",
        "MARKETING_ORIGIN" => "https://marketing.example.test"
      },
      Rails.root.join("bin/rails").to_s, "runner", <<~RUBY,
        config = Rails.application.config
        puts JSON.generate(
          hosts: config.hosts.map(&:to_s),
          cable_origins: config.action_cable.allowed_request_origins,
          force_ssl: config.force_ssl,
          hsts: config.ssl_options.fetch(:hsts, true),
          middleware: Rails.application.middleware.map(&:name),
          excluded: %w[/up /ready /].select { |path| config.host_authorization[:exclude].call(Rack::Request.new(Rack::MockRequest.env_for(path))) }
        )
      RUBY
      chdir: Rails.root
    )
    assert status.success?, output
    result = JSON.parse(output.lines.last)

    assert_equal %w[app.example.test marketing.example.test www.marketing.example.test], result.fetch("hosts")
    assert_equal [ "https://app.example.test" ], result.fetch("cable_origins")
    assert result.fetch("force_ssl")
    assert result.fetch("hsts")
    assert_equal %w[/up /ready], result.fetch("excluded")
    middleware = result.fetch("middleware")
    assert_operator middleware.index("ActionDispatch::HostAuthorization"), :<, middleware.index("ActionDispatch::SSL")
    assert_operator middleware.index("ActionDispatch::SSL"), :<, middleware.index("MarketingHost::Redirect")

    host_authorization = ActionDispatch::HostAuthorization.new(->(_env) { [ 200, {}, [ "ok" ] ] },
      result.fetch("hosts"))
    { "app.example.test" => 200, "marketing.example.test" => 200, "www.marketing.example.test" => 200,
      "elsewhere.example.test" => 403 }.each do |host, expected|
      status, = host_authorization.call(Rack::MockRequest.env_for("https://#{host}/", "HTTP_HOST" => host))
      assert_equal expected, status, host
    end
  end

  test "the www host permanently redirects to the marketing apex with path and query" do
    host! "www.#{MARKETING_HOST}"

    get "/privacy?utm_source=launch"
    assert_response :moved_permanently
    assert_equal "https://#{MARKETING_HOST}/privacy?utm_source=launch", response.location

    get "/dashboard"
    assert_response :moved_permanently
    assert_equal "https://#{MARKETING_HOST}/dashboard", response.location
    assert_nil response.headers["Set-Cookie"]
  end

  test "marketing pages, signup and public files are served on the marketing host" do
    host! MARKETING_HOST

    get "/"
    assert_response :success
    assets = Nokogiri::HTML(response.body).css("link[href^='/assets/'], script[src^='/assets/']")
      .map { |node| node["href"] || node["src"] }
    assert_not_empty assets

    get "/privacy"
    assert_response :success

    assert_difference -> { WaitlistSignup.count }, 1 do
      post "/waitlist", params: { email_address: "visitor@example.com", signup_form: "waitlist" }
    end
    assert_response :see_other
    assert_equal "https://#{MARKETING_HOST}/#waitlist-status", response.location
    assert_no_browser_session_cookie

    [ "/robots.txt", "/favicon.svg", *assets.uniq ].each do |path|
      get path
      assert_response :success, path
    end
  end

  test "authenticated routes on the marketing host redirect to the app origin without cookies" do
    host! MARKETING_HOST

    [ "/sign_in", "/dashboard", "/projects", "/settings/sessions", "/cable",
      "/integrations/github/oauth/callback?code=abc&state=xyz" ].each do |path|
      get path
      assert_response :moved_permanently, path
      assert_equal "#{APP_ORIGIN}#{path}", response.location
      assert_nil response.headers["Set-Cookie"], path
    end

    assert_no_difference -> { BrowserSession.count } do
      post "/session", params: { email_address: @user.email_address, password: "correct horse battery staple" }
    end
    assert_response :permanent_redirect
    assert_equal "#{APP_ORIGIN}/session", response.location
    assert_nil response.headers["Set-Cookie"]
  end

  test "the app host keeps serving sign-in with a host-only browser session cookie" do
    host! "dirigent.zmile.hr"

    post "/session", params: { email_address: @user.email_address, password: "correct horse battery staple" }
    assert_redirected_to dashboard_path
    cookie = set_cookie_lines.find { |line| line.start_with?("#{BrowserSession::COOKIE_NAME}=") }
    assert cookie, "sign-in sets the browser session cookie on the app host"
    refute_match(/;\s*domain=/i, cookie)

    get "/dashboard"
    assert_response :success
  end

  private

  def set_cookie_lines
    Array(response.headers["Set-Cookie"]).join("\n").split("\n")
  end

  def assert_no_browser_session_cookie
    refute set_cookie_lines.any? { |line| line.start_with?("#{BrowserSession::COOKIE_NAME}=") },
      "the marketing host never issues the browser session cookie"
  end
end
