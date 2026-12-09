require "test_helper"

class SingleOriginTest < ActionDispatch::IntegrationTest
  FOREIGN_ORIGIN = "https://spa.example.test".freeze
  # Routes and assets the retired Fastify API and React/Vite/Nginx SPA served.
  RETIRED_PATHS = [
    [ :get, "/v1/integrations/github/status" ],
    [ :get, "/v1/integrations/github/oauth/start" ],
    [ :get, "/v1/integrations/discord/status" ],
    [ :get, "/v1/integrations/discord/settings" ],
    [ :get, "/v1/integrations/discord/guilds" ],
    [ :put, "/v1/integrations/discord/settings" ],
    [ :post, "/v1/github/webhooks" ],
    [ :get, "/v1/openapi" ],
    [ :get, "/api/projects" ],
    [ :get, "/index.html" ],
    [ :get, "/vite.svg" ],
    [ :get, "/assets/index.js" ],
    [ :get, "/runs/1" ]
  ].freeze

  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Atlas")
    @project.create_repository_binding!(organization: @organization, provider_repository_id: "7601",
      owner: "example", name: "atlas", full_name: "example/atlas", default_branch: "main", private: true,
      html_url: "https://github.com/example/atlas")
  end

  test "no CORS middleware grants a foreign origin access to pages or the worker protocol" do
    refute Rails.application.middleware.any? { |middleware| middleware.name.to_s.match?(/cors/i) }
    refute defined?(Rack::Cors)

    [ "/worker/v1/sessions", "/session", "/github/webhooks" ].each do |path|
      process :options, path, headers: {
        "Origin" => FOREIGN_ORIGIN,
        "Access-Control-Request-Method" => "POST",
        "Access-Control-Request-Headers" => "authorization, content-type"
      }
      assert_no_cors_grant(path)
    end

    get sign_in_path, headers: { "Origin" => FOREIGN_ORIGIN }
    assert_response :success
    assert_no_cors_grant(sign_in_path)
  end

  test "retired API routes, SPA assets and history fallback are not served" do
    sign_in

    RETIRED_PATHS.each do |verb, path|
      process verb, path
      assert_response :not_found, "#{verb.upcase} #{path}"
    end
  end

  test "every product page loads only same-origin Rails assets, forms and live connections" do
    get root_path
    assert_same_origin_page(root_path)
    get sign_in_path
    assert_same_origin_page(sign_in_path)

    sign_in
    [ dashboard_path, activity_path, workers_path, projects_path, project_path(@project),
      integrations_path, browser_sessions_path ].each do |path|
      get path
      assert_response :success, path
      assert_same_origin_page(path)
    end
    assert_equal "/cable", Rails.application.config.action_cable.mount_path
  end

  test "the browser session cookie stays host-only and script-inaccessible" do
    sign_in
    cookie = Array(response.headers["Set-Cookie"]).join("\n").split("\n")
      .find { |line| line.start_with?("#{BrowserSession::COOKIE_NAME}=") }

    assert cookie, "sign-in sets the browser session cookie"
    assert_match(/;\s*httponly/i, cookie)
    assert_match(/;\s*samesite=lax/i, cookie)
    refute_match(/;\s*domain=/i, cookie)
  end

  private

  def sign_in
    post session_path, params: { email_address: @user.email_address, password: "correct horse battery staple" }
    assert_redirected_to dashboard_path
  end

  def assert_no_cors_grant(path)
    response.headers.each_key do |name|
      refute name.to_s.downcase.start_with?("access-control-"), "#{path} returned #{name}"
    end
  end

  def assert_same_origin_page(path)
    document = Nokogiri::HTML(response.body)
    # A canonical link names the indexed marketing URL; browsers never load it.
    references = document.css("script[src]").map { |node| node["src"] } +
      document.css("link[href]:not([rel=canonical])").map { |node| node["href"] } +
      document.css("img[src]").map { |node| node["src"] } +
      document.css("form[action]").map { |node| node["action"] }
    importmap = document.at_css("script[type='importmap']")
    assert importmap, "#{path} uses the Rails import map"
    references += JSON.parse(importmap.text).fetch("imports").values

    refute document.at_css("meta[name='action-cable-url']"), "#{path} overrides the live-connection origin"
    refute document.at_css("#root, #app[data-reactroot]"), "#{path} renders a client application root"
    references.each do |reference|
      assert reference.start_with?("/") && !reference.start_with?("//"), "#{path} references #{reference}"
      refute_match %r{\A/(?:v1|api)/}, reference, "#{path} references a retired JSON route"
    end

    references.select { |reference| reference.start_with?("/assets/") }.uniq.each do |asset|
      get asset
      assert_response :success, "#{path} references missing asset #{asset}"
    end
  end
end
