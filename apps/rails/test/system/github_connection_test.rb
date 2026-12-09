require "application_system_test_case"
require "socket"

class GithubConnectionTest < ApplicationSystemTestCase
  class SuccessfulGithubClient
    attr_accessor :authorization_origin

    def configured?
      true
    end

    def authorization_url(**)
      "#{authorization_origin}/oauth/authorize"
    end

    def exchange_code(code:, code_verifier:, redirect_uri:)
      Github::Token.new(
        access_token: "github-access-secret",
        refresh_token: "github-refresh-secret",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    end

    def user(access_token:)
      Github::User.new(id: "4242", login: "octocat")
    end
  end

  test "reconnect navigates the browser to GitHub with Turbo loaded" do
    organization, user, = create_foundation_records
    client = SuccessfulGithubClient.new
    GithubConnection.connect!(organization: organization, actor: user,
      account: client.user(access_token: nil),
      token: client.exchange_code(code: nil, code_verifier: nil, redirect_uri: nil))
    Github.client = client
    sign_in(user:, organization:)
    visit github_connection_path
    assert page.evaluate_script("typeof window.Turbo !== 'undefined'"), "Turbo must be loaded to reproduce the OAuth redirect"

    with_cross_site_provider(callback_url: "#authorized") do |provider_url|
      client.authorization_origin = provider_url.delete_suffix("/oauth/authorize")
      click_on "Reconnect GitHub"
      assert_current_path provider_url, url: true
      assert_link "Authorize"
    end
  ensure
    Github.reset_client!
  end

  test "an administrator completes OAuth after GitHub redirects back" do
    organization, user, = create_foundation_records
    sign_in(user:, organization:)
    browser_session = BrowserSession.active.find_by!(user: user, organization: organization)
    _attempt, state = GithubOauthAttempt.start!(
      organization: organization,
      browser_session: browser_session,
      initiated_by: user,
      return_to: projects_path
    )
    callback_url = callback_url_for(state: state)

    Github.client = SuccessfulGithubClient.new
    with_cross_site_provider(callback_url: callback_url) do |provider_url|
      visit provider_url
      click_on "Authorize"
    end

    assert_current_path projects_path
    assert_text "GitHub connected as octocat."
    assert GithubConnection.find_by!(organization: organization).usable?
  ensure
    Github.reset_client!
  end

  private

  def sign_in(user:, organization:)
    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    assert_current_path dashboard_path
  end

  def callback_url_for(state:)
    app_uri = URI.parse(page.current_url)
    query = URI.encode_www_form(code: "temporary-code", state: state)
    "#{app_uri.scheme}://#{app_uri.host}:#{app_uri.port}#{github_connection_oauth_callback_path}?#{query}"
  end

  def with_cross_site_provider(callback_url:)
    server = TCPServer.new("127.0.0.1", 0)
    thread = Thread.new do
      socket = server.accept
      while (line = socket.gets)
        break if line == "\r\n"
      end
      body = %(<a href="#{callback_url}">Authorize</a>)
      socket.write <<~RESPONSE.gsub("\n", "\r\n")
        HTTP/1.1 200 OK
        Content-Type: text/html
        Content-Length: #{body.bytesize}
        Connection: close

        #{body}
      RESPONSE
      socket.close
    end

    yield "http://provider.test:#{server.local_address.ip_port}/oauth/authorize"
  ensure
    server&.close
    thread&.join(1)
    thread&.kill if thread&.alive?
  end
end
