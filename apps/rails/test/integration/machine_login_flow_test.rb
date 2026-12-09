require "test_helper"

class MachineLoginFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @user, = create_foundation_records
    @member_of = Organization.create!(name: "Beta", slug: "beta")
    Membership.create!(organization: @member_of, user: @user, role: "member")
  end

  test "browser confirmation exchanges once for a machine login that identifies its user" do
    start_login(name: "build-box")
    exchange
    assert_equal "pending", response.parsed_body["status"]
    exchange
    assert_equal "slow_down", response.parsed_body["status"]

    get machine_login_confirmation_path
    assert_redirected_to sign_in_path
    sign_in(@user)
    assert_redirected_to machine_login_confirmation_path
    post machine_login_confirmation_path, params: { code: @code.downcase.insert(4, " ") }
    assert_response :success
    assert_equal "no-store", response.headers["Cache-Control"]
    assert_select "dd", text: @user.email_address
    assert_select "dd", text: "build-box"
    assert_no_difference "MachineLogin.count" do
      patch machine_login_confirmation_path, params: { code: @code, decision: "confirm" }
      assert_redirected_to machine_login_confirmation_path
    end

    travel 4.seconds do
      assert_difference "MachineLogin.count", 1 do
        exchange
        assert_response :success
      end
    end
    assert_equal "no-store", response.headers["Cache-Control"]
    token = response.parsed_body.fetch("machine_login")
    assert_match MachineLogin::TOKEN_PATTERN, token
    login = MachineLogin.last
    assert_equal [ @user, "build-box", nil, nil ], [ login.user, login.name, login.last_used_at, login.revoked_at ]
    assert_equal MachineLogin.digest(token), login.token_digest
    assert_not_includes login.attributes.values, token

    identify(token)
    assert_response :success
    assert_equal "no-store", response.headers["Cache-Control"]
    assert_equal({ "email_address" => @user.email_address }, response.parsed_body["user"])
    assert_equal [ @organization.slug ], response.parsed_body["organizations"].map { |organization| organization["slug"] },
      "only administered organizations are listed"
    assert_equal WorkerContract::V1::Session::PROTOCOL_VERSION, response.parsed_body["protocol_version"]
    assert_equal "build-box", response.parsed_body.dig("machine_login", "name")
    assert_not_nil login.reload.last_used_at

    assert_no_difference "MachineLogin.count" do
      travel(8.seconds) { exchange }
      assert_response :not_found
    end
    patch machine_login_confirmation_path, params: { code: @code, decision: "confirm" }
    assert_response :unprocessable_content
  end

  test "a code carried in a link never reaches the confirmation step" do
    start_login(name: "attacker-box")
    sign_in(@user)
    get machine_login_confirmation_path, params: { code: @code }
    assert_response :success
    assert_equal "no-store", response.headers["Cache-Control"]
    assert_select "h2", text: "Enter the code from your terminal"
    assert_select "input[name=code]:not([value])"
    assert_select "dd", text: "attacker-box", count: 0
    assert_select "input[name=decision]", count: 0
    assert_not_includes response.body, @code
    assert_not_includes response.body, "attacker-box"
    travel(4.seconds) { exchange }
    assert_equal "pending", response.parsed_body["status"]
  end

  test "the typed code step refuses a cross-site form without the page's token" do
    start_login
    sign_in(@user)
    ActionController::Base.allow_forgery_protection = true
    post machine_login_confirmation_path, params: { code: @code }
    assert_response :unprocessable_content
    assert_not_includes response.body, @code
  ensure
    ActionController::Base.allow_forgery_protection = false
  end

  test "an unknown or expired typed code shows the unavailable message" do
    start_login
    sign_in(@user)
    post machine_login_confirmation_path, params: { code: "ZZZZ-ZZZZ" }
    assert_response :unprocessable_content
    assert_match "unavailable, expired or already used", response.body
    assert_select "input[name=decision]", count: 0
    travel 11.minutes do
      post machine_login_confirmation_path, params: { code: @code }
      assert_response :unprocessable_content
      assert_match "unavailable, expired or already used", response.body
      assert_select "input[name=decision]", count: 0
    end
  end

  test "expired cancelled and unknown codes never issue a machine login" do
    start_login
    post "/worker/v1/machine-login-requests/exchange", headers: { "Authorization" => "Bearer #{@code}" }
    assert_response :not_found
    assert_equal "not_found", response.parsed_body.dig("error", "code")
    travel 11.minutes do
      exchange
      assert_response :not_found
      assert_match "dirigent login", response.parsed_body.dig("error", "message")
      sign_in(@user)
      patch machine_login_confirmation_path, params: { code: @code, decision: "confirm" }
      assert_response :unprocessable_content
    end

    start_login
    delete "/worker/v1/machine-login-requests", headers: { "Authorization" => "Bearer #{@token}" }
    assert_response :no_content
    exchange
    assert_response :not_found

    start_login
    patch machine_login_confirmation_path, params: { code: @code, decision: "cancel" }
    assert_redirected_to machine_login_confirmation_path
    exchange
    assert_response :not_found
    assert_empty MachineLogin.all
  end

  test "a disabled user can neither confirm nor receive a machine login" do
    start_login
    sign_in(@user)
    login_request = MachineLoginRequest.last
    @user.update!(disabled_at: Time.current)
    assert_raises(MachineLoginRequest::Unavailable) { login_request.confirm!(actor: @user) }
    assert_nil login_request.reload.confirmed_by
    @user.update!(disabled_at: nil)
    sign_in(@user)
    patch machine_login_confirmation_path, params: { code: @code, decision: "confirm" }
    @user.update!(disabled_at: Time.current)
    travel(4.seconds) { exchange }
    assert_response :not_found
    assert_empty MachineLogin.all
  end

  test "revoked logins and logins of disabled users stop working" do
    login, token = MachineLogin.issue!(user: @user, name: "laptop")
    identify(token)
    assert_response :success

    @user.update!(disabled_at: Time.current)
    identify(token)
    assert_signed_out
    @user.update!(disabled_at: nil)
    identify(token)
    assert_response :success

    delete "/worker/v1/machine-login", headers: { "Authorization" => "Bearer #{token}" }
    assert_response :no_content
    assert_not_nil login.reload.revoked_at
    identify(token)
    assert_signed_out

    identify("dgm_v1_#{"a" * 43}")
    assert_signed_out
    get "/worker/v1/machine-login"
    assert_signed_out
  end

  test "browser settings list the user's machine logins and revoke one" do
    laptop, laptop_token = MachineLogin.issue!(user: @user, name: "laptop")
    MachineLogin.issue!(user: @user, name: "build-box")
    _, other_admin, = create_foundation_records(email: "other@example.com", slug: "other")
    foreign, = MachineLogin.issue!(user: other_admin, name: "foreign-machine")
    identify(laptop_token)

    sign_in(@user)
    get browser_sessions_path
    assert_response :success
    assert_select "##{ActionView::RecordIdentifier.dom_id(laptop)} td", text: "laptop"
    assert_select "td", text: "build-box"
    assert_select "td", text: "Never"
    assert_select "td", text: "foreign-machine", count: 0

    delete machine_login_path(foreign)
    assert_response :not_found
    assert_nil foreign.reload.revoked_at

    delete machine_login_path(laptop)
    assert_redirected_to browser_sessions_path
    follow_redirect!
    assert_select "td", text: "laptop", count: 0
    identify(laptop_token)
    assert_signed_out
  end

  test "login requests from another protocol revision are told to update" do
    post "/worker/v1/machine-login-requests", params: { name: "laptop", protocol_version: "2026-11-12" }, as: :json
    assert_response :bad_request
    assert_match "update Dirigent", response.parsed_body.dig("error", "message")
    post "/worker/v1/machine-login-requests", params: { name: "bad\nname", protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION }, as: :json
    assert_response :bad_request
    assert_empty MachineLoginRequest.all
  end

  test "login endpoints are rate limited with a worker error" do
    31.times { post "/worker/v1/machine-login-requests", params: start_params, as: :json }
    assert_response :too_many_requests
    assert_equal [ "temporarily_unavailable", true ], response.parsed_body["error"].values_at("code", "retryable")
  end

  test "retention removes expired requests and long-revoked logins" do
    expired, = MachineLoginRequest.start!(name: "old")
    expired.update!(expires_at: 1.second.ago)
    active, = MachineLoginRequest.start!(name: "new")
    revoked, = MachineLogin.issue!(user: @user, name: "gone")
    revoked.update!(revoked_at: 40.days.ago)
    current, = MachineLogin.issue!(user: @user, name: "current")
    result = Operations::Retention.sweep(batch_size: 1)
    assert_equal [ 1, 1 ], result.values_at(:machine_login_requests, :machine_logins)
    assert_equal [ active ], MachineLoginRequest.all.to_a
    assert_equal [ current ], MachineLogin.all.to_a
  end

  private

  def start_params(name: "laptop")
    { name: name, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION }
  end

  def start_login(name: "laptop")
    post "/worker/v1/machine-login-requests", params: start_params(name: name), as: :json
    assert_response :created
    assert_equal "no-store", response.headers["Cache-Control"]
    @token, @code = response.parsed_body.values_at("device_token", "code")
    assert_equal "/machine-login", response.parsed_body["verification_path"]
    assert_equal Digest::SHA256.hexdigest(@token), MachineLoginRequest.last.device_token_digest
  end

  def exchange
    post "/worker/v1/machine-login-requests/exchange", headers: { "Authorization" => "Bearer #{@token}" }
  end

  def identify(token)
    get "/worker/v1/machine-login", headers: { "Authorization" => "Bearer #{token}" }
  end

  def assert_signed_out
    assert_response :unauthorized
    assert_equal "unauthenticated", response.parsed_body.dig("error", "code")
    assert_match "run `dirigent login`", response.parsed_body.dig("error", "message")
  end

  def sign_in(user)
    post session_path, params: { email_address: user.email_address, password: "correct horse battery staple" }
  end
end
