require "test_helper"

class ProjectStatusChannelTest < ActionCable::Channel::TestCase
  tests ProjectStatusChannel

  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Operations")
    @browser_session, = BrowserSession.issue!(user: @user, organization: @organization)
    stub_connection browser_session_id: @browser_session.id
  end

  test "subscribes to the signed operational stream for an authorized project" do
    subscribe(signed_stream_name: signed_stream(@project), project_id: @project.id)

    assert subscription.confirmed?
    assert_has_stream verified_stream(@project)
  end

  test "rejects a valid stream signed for a project in another organization" do
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_user = User.create!(email_address: "elsewhere@example.com", password: "correct horse battery staple")
    other_project = Project.create!(organization: other_organization, created_by: other_user, name: "Private")

    subscribe(signed_stream_name: signed_stream(other_project), project_id: other_project.id)

    assert subscription.rejected?
  end

  test "rejects a tampered stream identity for an inaccessible project" do
    subscribe(signed_stream_name: "not-a-signed-stream", project_id: -1)

    assert subscription.rejected?
  end

  test "a committed task transition refreshes the durable project stream" do
    binding = @project.create_repository_binding!(
      organization: @organization,
      provider_repository_id: "6464",
      owner: "Acme",
      name: "Operations",
      full_name: "Acme/Operations",
      normalized_full_name: "acme/operations",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Operations"
    )
    monitor = ResourceMonitor.create!(
      organization: @organization,
      project: @project,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 64
    )
    task = monitor.create_task!(project: @project, repository_binding: binding, public_id: SecureRandom.uuid, status: "running")

    assert_broadcasts verified_stream(@project), 1 do
      task.update!(status: "blocked", failure_code: "operator_cancelled", summary: "Task explicitly abandoned")
    end
  end

  private

  def signed_stream(project)
    Turbo::StreamsChannel.signed_stream_name([ project, :operations ])
  end

  def verified_stream(project)
    Turbo::StreamsChannel.verified_stream_name(signed_stream(project))
  end
end
