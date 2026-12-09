require "application_system_test_case"

class DurableStatusTest < ApplicationSystemTestCase
  test "a committed Turbo status remains after reconnect and revoked access is rejected" do
    organization, user, organization_status = create_foundation_records

    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"

    assert_text "No work scheduled"
    connect_turbo_cable_stream_sources
    NoopCommandJob.perform_now(NoopCommand.create!(organization_status: organization_status).id)
    assert_text "No-op command completed"

    refresh
    assert_text "No-op command completed"
    connect_turbo_cable_stream_sources

    BrowserSession.active.find_by!(user: user).revoke!
    organization_status.update!(detail: "Must not reach revoked browser")
    assert_no_text "Must not reach revoked browser", wait: 1

    visit dashboard_path
    assert_current_path sign_in_path
  end

  test "membership revocation disconnects a project operational stream" do
    organization, user, = create_foundation_records
    project = Project.create!(organization: organization, created_by: user, name: "Operations")
    binding = project.create_repository_binding!(
      organization: organization,
      provider_repository_id: "6464",
      owner: "Acme",
      name: "Operations",
      full_name: "Acme/Operations",
      normalized_full_name: "acme/operations",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Operations"
    )

    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    assert_text "No work scheduled"
    visit project_path(project)
    assert_selector "turbo-cable-stream-source[connected][channel='ProjectStatusChannel']", visible: :all

    Membership.find_by!(organization: organization, user: user).destroy!
    assert_no_selector "turbo-cable-stream-source[connected]", visible: :all
    monitor = ResourceMonitor.create!(
      organization: organization,
      project: project,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 64
    )
    monitor.create_task!(project: project, repository_binding: binding, public_id: SecureRandom.uuid, status: "running")

    assert_no_text "Issue 64"
    visit project_path(project)
    assert_current_path sign_in_path
  end
end
