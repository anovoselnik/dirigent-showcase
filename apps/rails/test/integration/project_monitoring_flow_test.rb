require "test_helper"

class ProjectMonitoringFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @admin, = create_foundation_records
    @member = User.create!(email_address: "member@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @organization, user: @member, role: "member")
    @project = Project.create!(organization: @organization, created_by: @admin, name: "Status")
    @binding = @project.create_repository_binding!(
      organization: @organization,
      provider_repository_id: "6262",
      owner: "Acme",
      name: "Status",
      full_name: "Acme/Status",
      normalized_full_name: "acme/status",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Status"
    )
  end

  teardown { Rails.cache.clear }

  test "Rails exposes webhook delivery while the worker owns observation" do
    @binding.update!(last_webhook_at: Time.utc(2026, 9, 4, 9, 30))
    sign_in(@admin)
    get project_path(@project, tab: "monitoring")
    assert_response :success
    assert_select "[data-testid='repository-monitoring']" do
      assert_select "*", text: /Worker owns repository observation/
      assert_select "time[datetime='2026-09-04T09:30:00Z']"
    end
  end

  test "a project in another organization is not enumerable" do
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_user = User.create!(email_address: "elsewhere@example.com", password: "correct horse battery staple")
    other_project = Project.create!(organization: other_organization, created_by: other_user, name: "Private")
    sign_in(@admin)

    get project_path(other_project)

    assert_response :not_found
    assert_not_includes response.body, "Private"
  end

  private

  def sign_in(user)
    post session_path, params: {
      email_address: user.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }
    assert_redirected_to dashboard_path
  end
end
