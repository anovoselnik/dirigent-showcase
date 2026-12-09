require "application_system_test_case"

class IdentityAdministrationTest < ApplicationSystemTestCase
  test "a user switches organizations and all subsequent pages follow the new scope" do
    first_organization, user, first_status = create_foundation_records
    second_organization = Organization.create!(name: "Beta", slug: "beta")
    Membership.create!(organization: second_organization, user: user, role: "member")
    second_status = OrganizationStatus.create!(organization: second_organization, state: "ready", detail: "Beta is ready")
    create_project(organization: first_organization, user: user, name: "Private to Acme", repository_id: "101")
    create_project(organization: second_organization, user: user, name: "Visible in Beta", repository_id: "202")

    sign_in(user:, organization: first_organization)
    assert_selector ".user-account", text: user.email_address
    original_session = BrowserSession.active.find_by!(user: user, organization: first_organization)

    find(".workspace-switcher summary").click
    select "Beta", from: "Current organization"
    click_on "Switch organization"

    assert_text "Beta is ready"
    assert_no_text "No work scheduled"
    assert_predicate original_session.reload, :revoked?
    assert BrowserSession.active.exists?(user: user, organization: second_organization)
    connect_turbo_cable_stream_sources
    first_status.update!(detail: "Must remain in Acme")
    second_status.update!(detail: "Beta live update")
    assert_text "Beta live update"
    assert_no_text "Must remain in Acme"

    click_on "Projects"
    assert_text "Visible in Beta"
    assert_no_text "Private to Acme"
  end

  test "an administrator inspects and revokes an active organization session" do
    organization, admin, = create_foundation_records
    member = User.create!(email_address: "member@example.com", password: "correct horse battery staple")
    Membership.create!(organization: organization, user: member, role: "member")
    member_session, = BrowserSession.issue!(user: member, organization: organization)

    sign_in(user: admin, organization: organization)
    assert_selector ".user-account", text: admin.email_address
    click_on "Active sessions"

    assert_text admin.email_address
    assert_text member.email_address
    assert_text "Current session"
    within "#browser_session_#{member_session.id}" do
      click_on "Revoke"
    end

    assert_text "Session revoked."
    assert_predicate member_session.reload, :revoked?
    assert_no_selector "#browser_session_#{member_session.id}"
  end

  test "disabling a user ends HTML access and the existing live connection" do
    organization, user, organization_status = create_foundation_records

    sign_in(user: user, organization: organization)
    assert_text "No work scheduled"
    connect_turbo_cable_stream_sources

    user.update!(disabled_at: Time.current)
    organization_status.update!(detail: "Must not reach disabled user")

    assert_no_text "Must not reach disabled user", wait: 1
    visit dashboard_path
    assert_current_path sign_in_path
    assert_empty BrowserSession.active.where(user: user)
  end

  test "an expiring session ends HTML access and the existing live connection" do
    organization, user, organization_status = create_foundation_records

    sign_in(user: user, organization: organization)
    assert_text "No work scheduled"
    connect_turbo_cable_stream_sources
    browser_session = BrowserSession.active.find_by!(user: user)

    travel_to(browser_session.expires_at + 1.second) do
      ExpireBrowserSessionJob.perform_now(browser_session.id)
      organization_status.update!(detail: "Must not reach expired session")

      assert_no_text "Must not reach expired session", wait: 1
      visit dashboard_path
      assert_current_path sign_in_path
      assert_predicate browser_session.reload, :revoked?
    end
  end

  test "changing a membership role ends the scoped session and live connection" do
    organization, user, organization_status = create_foundation_records

    sign_in(user: user, organization: organization)
    assert_text "No work scheduled"
    connect_turbo_cable_stream_sources

    Membership.find_by!(organization: organization, user: user).update!(role: "member")
    organization_status.update!(detail: "Must not reach changed membership")

    assert_no_text "Must not reach changed membership", wait: 1
    visit github_connection_path
    assert_text "You cannot perform this action"
    assert BrowserSession.active.exists?(user: user, organization: organization)
  end

  test "an administrator sees provider health and safe recovery details" do
    organization, user, = create_foundation_records
    github_connection = GithubConnection.create!(
      organization: organization,
      connected_by: user,
      account_id: "4242",
      account_login: "octocat",
      access_token: "github-secret",
      scopes: %w[read:user repo],
      access_token_expires_at: 8.hours.from_now
    )
    DiscordConnection.create!(
      organization: organization,
      connected_by: user,
      account_id: "4343",
      account_username: "octodiscord",
      access_token: "expired-discord-secret",
      scopes: %w[identify guilds],
      access_token_expires_at: 1.hour.ago,
      last_error_code: "discord_refresh_unavailable"
    )

    sign_in(user: user, organization: organization)
    assert_selector ".user-account", text: user.email_address
    click_on "Integrations"

    assert_selector ".integration-heading", text: /GitHub.*Connected/m
    assert_text "octocat"
    assert_selector ".integration-heading", text: /Discord.*Reconnect required/m
    assert_text "Discord authorization expired. Reconnect Discord."

    click_on "View GitHub"
    assert_text "Connection health: Connected"
    assert_text "Scopes: read:user, repo"
    assert_text github_connection.access_token_expires_at.year.to_s

    visit integrations_path
    click_on "View Discord"
    assert_text "Connection health: Reconnect required"
    assert_text "Last failure: Discord authorization expired. Reconnect Discord."
  end

  private

  def sign_in(user:, organization:)
    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
  end

  def create_project(organization:, user:, name:, repository_id:)
    project = Project.create!(organization: organization, created_by: user, name: name)
    project.create_repository_binding!(
      organization: organization,
      provider_repository_id: repository_id,
      owner: organization.slug,
      name: name.parameterize,
      full_name: "#{organization.slug}/#{name.parameterize}",
      normalized_full_name: "#{organization.slug}/#{name.parameterize}",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/#{organization.slug}/#{name.parameterize}"
    )
  end
end
