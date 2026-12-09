require "test_helper"

class BrowserSessionFlowTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @user, @organization_status = create_foundation_records
    ActionController::Base.allow_forgery_protection = true
    Rails.cache.clear
  end

  teardown do
    ActionController::Base.allow_forgery_protection = false
    Rails.cache.clear
  end

  test "an authenticated user sees durable organization status" do
    sign_in

    assert_redirected_to dashboard_path
    follow_redirect!
    assert_response :success
    assert_select "[data-testid='identity']", text: /operator@example.com/
    assert_select "[data-testid='identity']", text: /Acme/
    assert_select "#organization_status_#{@organization_status.id}", text: /idle.*No work scheduled/m
  end

  test "cross-organization status is hidden" do
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_status = OrganizationStatus.create!(organization: other_organization, state: "idle", detail: "Private")
    sign_in
    follow_redirect!

    assert_response :success
    assert_select "#organization_status_#{@organization_status.id}"
    assert_select "#organization_status_#{other_status.id}", count: 0
    assert_no_match "Private", response.body
    assert_equal "idle", other_status.reload.state
  end

  test "revoking a durable browser session rejects the next HTML request" do
    sign_in
    browser_session = BrowserSession.active.find_by!(user: @user)
    browser_session.revoke!

    get dashboard_path

    assert_redirected_to sign_in_path
  end

  test "sign out revokes the durable session" do
    sign_in
    browser_session = BrowserSession.active.find_by!(user: @user)
    follow_redirect!

    delete session_path, params: { authenticity_token: form_token }

    assert_redirected_to sign_in_path
    assert_predicate browser_session.reload, :revoked?
  end

  test "successful reauthentication rotates and revokes the prior browser session" do
    sign_in
    prior_session = BrowserSession.active.find_by!(user: @user)
    follow_redirect!
    get sign_in_path

    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }

    assert_redirected_to dashboard_path
    assert_predicate prior_session.reload, :revoked?
    assert_equal 1, BrowserSession.active.where(user: @user).count
  end

  test "session mutations require a valid CSRF token" do
    post session_path, params: {
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }

    assert_response :unprocessable_content
    assert_empty BrowserSession.active
  end

  test "unknown and known accounts receive the same safe sign-in failure" do
    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: "unknown@example.com",
      password: "wrong password",
      organization_slug: @organization.slug
    }
    unknown_failure = response.body

    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "wrong password",
      organization_slug: @organization.slug
    }

    assert_response :unprocessable_content
    assert_select "[role='alert']", text: "Unable to sign in. Check your email and password or contact your administrator."
    assert_includes unknown_failure, "Unable to sign in. Check your email and password or contact your administrator."
  end

  test "sign-in attempts are throttled" do
    get sign_in_path

    5.times do
      post session_path, params: {
        authenticity_token: form_token,
        email_address: @user.email_address,
        password: "wrong password",
        organization_slug: @organization.slug
      }
      assert_response :unprocessable_content
    end

    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "wrong password",
      organization_slug: @organization.slug
    }

    assert_response :too_many_requests
    assert_select "[role='alert']", text: /Too many sign-in attempts/
  end

  test "sign in needs only email and password and remembers an accessible workspace" do
    other = Organization.create!(name: "Beta", slug: "beta-login")
    Membership.create!(organization: other, user: @user, role: "member")
    BrowserSession.issue!(user: @user, organization: other)

    get sign_in_path
    assert_select "input[name='organization_slug']", count: 0
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple"
    }

    assert_redirected_to dashboard_path
    assert_equal other, BrowserSession.order(:id).last.organization
  end

  test "a removed membership is never restored by workspace selection" do
    other = Organization.create!(name: "Beta", slug: "removed-login")
    membership = Membership.create!(organization: other, user: @user, role: "member")
    BrowserSession.issue!(user: @user, organization: other)
    membership.destroy!

    sign_in

    assert_redirected_to dashboard_path
    assert_equal @organization, BrowserSession.order(:id).last.organization
  end

  test "accounts without membership and disabled accounts cannot sign in" do
    @user.memberships.destroy_all
    sign_in
    assert_response :unprocessable_content
    assert_empty BrowserSession.active

    Membership.create!(organization: @organization, user: @user, role: "admin")
    @user.update!(disabled_at: Time.current)
    sign_in
    assert_response :unprocessable_content
    assert_empty BrowserSession.active
  end

  test "a stale workspace hint falls back to a current membership" do
    other = Organization.create!(name: "Beta", slug: "stale-hint")
    membership = Membership.create!(organization: other, user: @user, role: "member")
    BrowserSession.issue!(user: @user, organization: other)
    membership.destroy!

    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: other.slug
    }

    assert_redirected_to dashboard_path
    assert_equal @organization, BrowserSession.order(:id).last.organization
  end

  test "an accessible normalized workspace hint takes precedence over the last session" do
    other = Organization.create!(name: "Beta", slug: "valid-hint")
    Membership.create!(organization: other, user: @user, role: "member")
    BrowserSession.issue!(user: @user, organization: @organization)

    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: "  VALID-HINT  "
    }

    assert_redirected_to dashboard_path
    assert_equal other, BrowserSession.order(:id).last.organization
  end

  private

  def sign_in
    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple"
    }
  end

  def form_token
    document = Nokogiri::HTML(response.body)
    document.at_css("meta[name='csrf-token']")&.[]("content") ||
      document.at_css("input[name='authenticity_token']")["value"]
  end
end
