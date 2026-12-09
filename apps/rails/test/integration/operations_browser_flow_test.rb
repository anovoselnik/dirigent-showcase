require "test_helper"

class OperationsBrowserFlowTest < ActionDispatch::IntegrationTest
  include ActiveJob::TestHelper

  setup do
    Rails.cache.clear
    @organization, @admin, = create_foundation_records
    @member = User.create!(email_address: "member68@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @organization, user: @member, role: "member")
    @project = Project.create!(organization: @organization, created_by: @admin, name: "Operations")
    @binding = @project.create_repository_binding!(
      organization: @organization,
      provider_repository_id: "6801",
      owner: "Acme",
      name: "Operations",
      full_name: "Acme/Operations",
      normalized_full_name: "acme/operations",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Operations"
    )
    @monitor = ResourceMonitor.create!(
      organization: @organization,
      project: @project,
      repository_binding: @binding,
      resource_kind: "issue",
      resource_number: 68
    )
  end

  test "an administrator requests fresh tasks and a member cannot" do
    sign_in(@admin)

    task = @monitor.create_task!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, status: "deferred", next_check_at: 1.hour.from_now, retry_count: 2)
    get project_path(@project)
    assert_select "form[action='#{project_task_request_path(@project)}']"
    post project_task_request_path(@project)
    assert_redirected_to project_path(@project, anchor: "tasks")
    assert task.reload.request_id
    assert_nil task.next_check_at
    assert_equal 0, task.retry_count
    assert_equal "deferred", task.status

    delete session_path
    sign_in(@member)
    get project_path(@project)
    assert_select "form[action='#{project_task_request_path(@project)}']", count: 0
    assert_no_enqueued_jobs do
      post project_task_request_path(@project)
    end
    assert_response :forbidden
  end

  test "a running attempt keeps its retry budget when fresh tasks are requested" do
    task = @monitor.create_task!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, status: "running", retry_count: 1)
    Tasks.request_fresh!(project: @project, actor: @admin)
    assert_equal [ "running", 1 ], [ task.reload.status, task.retry_count ]
    assert task.request_id
  end

  test "an unbound project cannot request fresh tasks" do
    project = Project.create!(organization: @organization, created_by: @admin, name: "Awaiting repository")
    sign_in(@admin)
    assert_no_enqueued_jobs do
      post project_task_request_path(project)
    end
    assert_response :not_found
    assert_empty project.tasks
  end

  test "task request paths are tenant scoped" do
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere68")
    other_admin = User.create!(email_address: "elsewhere68@example.com", password: "correct horse battery staple")
    Membership.create!(organization: other_organization, user: other_admin, role: "admin")
    other_project = Project.create!(organization: other_organization, created_by: other_admin, name: "Private")
    other_task = other_project.resource_monitors.create!(organization: other_organization,
      repository_binding: other_project.create_repository_binding!(organization: other_organization, provider_repository_id: "6899",
        owner: "Else", name: "Private", full_name: "Else/Private", default_branch: "main", private: true, html_url: "https://github.com/Else/Private"),
      resource_kind: "issue", resource_number: 1).create_task!(project: other_project, repository_binding: other_project.repository_binding,
      public_id: SecureRandom.uuid, status: "deferred")

    sign_in(@admin)
    post project_task_request_path(other_project)
    assert_response :not_found
    assert_nil other_task.reload.request_id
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
