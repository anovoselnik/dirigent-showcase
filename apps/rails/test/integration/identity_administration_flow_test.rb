require "test_helper"

class IdentityAdministrationFlowTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @admin, = create_foundation_records
    @member = User.create!(email_address: "member69@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @organization, user: @member, role: "member")
    @other_organization = Organization.create!(name: "Other", slug: "other69")
    OrganizationStatus.create!(organization: @other_organization, state: "idle", detail: "Private")
    Rails.cache.clear
  end

  teardown { Rails.cache.clear }

  test "organization switching accepts only a current membership and rotates the session" do
    Membership.create!(organization: @other_organization, user: @admin, role: "admin")
    sign_in(user: @admin, organization: @organization)
    original_session = BrowserSession.active.find_by!(user: @admin, organization: @organization)

    patch current_organization_path, params: { organization_id: @other_organization.id }

    assert_redirected_to dashboard_path
    assert_predicate original_session.reload, :revoked?
    assert BrowserSession.active.exists?(user: @admin, organization: @other_organization)

    foreign_organization = Organization.create!(name: "Foreign", slug: "foreign69")
    OrganizationStatus.create!(organization: foreign_organization, state: "idle", detail: "Hidden")
    patch current_organization_path, params: { organization_id: foreign_organization.id }

    assert_response :not_found
    assert BrowserSession.active.exists?(user: @admin, organization: @other_organization)
  end

  test "session administration gives members self-service and administrators organization scope" do
    foreign_user = User.create!(email_address: "foreign69@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @other_organization, user: foreign_user, role: "admin")
    foreign_session, = BrowserSession.issue!(user: foreign_user, organization: @other_organization)
    member_session, = BrowserSession.issue!(user: @member, organization: @organization)

    sign_in(user: @member, organization: @organization)
    get browser_sessions_path
    assert_response :success
    assert_select "#browser_session_#{member_session.id}"
    assert_select "tr", text: /#{@admin.email_address}/, count: 0
    assert_select "#browser_session_#{foreign_session.id}", count: 0
    delete browser_session_path(member_session)
    assert_redirected_to browser_sessions_path
    assert_predicate member_session.reload, :revoked?
    delete browser_session_path(foreign_session)
    assert_response :not_found
    delete session_path

    member_session, = BrowserSession.issue!(user: @member, organization: @organization)
    sign_in(user: @admin, organization: @organization)
    get browser_sessions_path
    assert_response :success
    assert_select "#browser_session_#{member_session.id}"
    assert_select "#browser_session_#{foreign_session.id}", count: 0

    delete browser_session_path(foreign_session)
    assert_response :not_found
    assert_not_predicate foreign_session.reload, :revoked?

    delete browser_session_path(member_session)
    assert_redirected_to browser_sessions_path
    assert_predicate member_session.reload, :revoked?
  end

  test "integration health is visible only to organization administrators" do
    sign_in(user: @member, organization: @organization)

    get integrations_path

    assert_response :forbidden
  end

  private

  def sign_in(user:, organization:)
    post session_path, params: {
      email_address: user.email_address,
      password: "correct horse battery staple",
      organization_slug: organization.slug
    }
    assert_redirected_to dashboard_path
  end
end
