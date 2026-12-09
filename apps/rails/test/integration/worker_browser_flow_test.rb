require "test_helper"

class WorkerBrowserFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @admin, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @admin, name: "Workers")
    @binding = @project.create_repository_binding!(
      organization: @organization,
      provider_repository_id: "6802",
      owner: "Acme",
      name: "Workers",
      full_name: "Acme/Workers",
      normalized_full_name: "acme/workers",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Workers"
    )
    @connected = create_worker("workstation", last_seen_at: 30.seconds.ago, health_state: "busy")
    @disconnected = create_worker("old-laptop", last_seen_at: 10.minutes.ago, health_state: "idle")
    create_worker_history
  end

  test "worker list filters derived connectivity and paginates in a Turbo frame" do
    sign_in

    get project_workers_path(@project), params: { connectivity: "connected" }

    assert_response :success
    assert_select "turbo-frame#workers"
    assert_select "form[aria-label='Filter worker engines']"
    assert_select "[data-testid='worker-#{@connected.public_id}']",
      text: /Connected.*busy.*Owner: workstation.*Current work: Issue #68 · Implementing/im
    assert_select "[data-testid='worker-#{@disconnected.public_id}']", count: 0
    assert_select "[data-testid='local-diagnostics']", text: /local command center.*activity journal/i
  end

  test "worker detail shows protocol identity current work and local guidance" do
    sign_in

    get project_worker_path(@project, @connected)

    assert_response :success
    assert_select "[data-testid='worker-detail']", text: /Connected.*Protocol #{WorkerContract::V1::Session::PROTOCOL_VERSION}.*Execution owner.*Current work.*Issue #68 — Implementing · attempt 2/m
    assert_select "[data-testid='local-diagnostics']", text: /local command center.*activity journal/i
    assert_not_includes response.body, "raw_output"
  end

  test "worker identifiers are scoped through the current tenant and project" do
    other_project = Project.create!(organization: @organization, created_by: @admin, name: "Other")
    sign_in

    get project_worker_path(other_project, @connected)
    assert_response :not_found

    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere-worker")
    other_admin = User.create!(email_address: "elsewhere-worker@example.com", password: "correct horse battery staple")
    Membership.create!(organization: other_organization, user: other_admin, role: "admin")
    foreign_project = Project.create!(organization: other_organization, created_by: other_admin, name: "Private")
    get project_workers_path(foreign_project)
    assert_response :not_found
  end

  private

  def create_worker(name, last_seen_at:, health_state:)
    issued = issue_machine_login(@admin)
    @project.worker_sessions.create!(
      organization: @organization,
      machine_login: issued.login,
      public_id: SecureRandom.uuid,
      run_id: SecureRandom.uuid, engine_id: SecureRandom.uuid, owner: name,
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
      client_name: name,
      client_version: "0.4.0",
      health_state: health_state,
      last_seen_at: last_seen_at
    )
  end

  def create_worker_history
    @project.update_columns(execution_session_id: @connected.id)
    monitor = ResourceMonitor.create!(organization: @organization, project: @project, repository_binding: @binding, resource_kind: "issue", resource_number: 68)
    task = monitor.create_task!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, status: "running", attempt_count: 2)
    task.task_attempts.create!(public_id: SecureRandom.uuid, run_id: @connected.run_id, number: 1, status: "interrupted", started_at: 5.minutes.ago)
    task.task_attempts.create!(public_id: SecureRandom.uuid, run_id: @connected.run_id, number: 2, status: "running", started_at: Time.current)
  end

  def sign_in
    post session_path, params: {
      email_address: @admin.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }
    assert_redirected_to dashboard_path
  end
end
