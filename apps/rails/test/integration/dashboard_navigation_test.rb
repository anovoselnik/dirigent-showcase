require "test_helper"

class DashboardNavigationTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @user, = create_foundation_records
    other, other_user, = create_foundation_records(email: "other@example.test", slug: "other-workspace")
    @project = create_project(@organization, @user, "Atlas", "1")
    @foreign_project = create_project(other, other_user, "Private repository", "2")
    @current = create_task(@project, 12, "blocked")
    create_task(@project, 13, "blocked", failure_code: "operator_cancelled")
    create_task(@foreign_project, 99, "blocked")
    post session_path, params: { email_address: @user.email_address, password: "correct horse battery staple" }
  end

  test "overview scopes activity and attention to current membership and active decisions" do
    get dashboard_path
    assert_response :success
    assert_select "#needs-attention", text: /Issue 12.*Choose a policy/m
    assert_select "#needs-attention", text: /Issue 13/, count: 0
    assert_select "#needs-attention", text: /Issue 99/, count: 0
    assert_no_match "Private repository", response.body
    assert_select ".nav-item[aria-current='page']", text: /Overview/
  end

  test "signed-in pages opt out of hover prefetch so it cannot overwrite a pending flash" do
    get dashboard_path
    assert_response :success
    # Every signed-in page rewrites the session cookie, so a prefetch still in
    # flight when a form redirects would replace the cookie carrying its flash.
    assert_not_nil response.headers["set-cookie"]
    assert_select "meta[name='turbo-prefetch'][content='false']", count: 1
  end

  test "activity filters are tenant scoped and paginate" do
    21.times { |number| create_task(@project, number + 100, "deferred") }
    get activity_path(state: "waiting")
    assert_response :success
    assert_select "tbody tr", count: 20
    assert_select "a[href=?]", activity_path(state: "waiting", page: 2)
    assert_no_match "Private repository", response.body
    get activity_path(state: "waiting", page: 2)
    assert_select "tbody tr", count: 1
    get activity_path(state: "attention")
    assert_select "tbody tr", count: 1
    assert_select "tbody tr[data-state='deferred']", count: 0
  end

  test "ready metric counts only current merge-ready pull requests" do
    ready = create_task(@project, 200, "deferred", kind: "pull_request", outcome: { "merge_readiness" => { "decision" => "ready" } })
    create_task(@project, 201, "deferred", kind: "pull_request", outcome: { "merge_readiness" => { "decision" => "ready" } }).resource_monitor.update!(event_cursor: 2, consumed_event_cursor: 1)
    create_task(@foreign_project, 202, "deferred", kind: "pull_request", outcome: { "merge_readiness" => { "decision" => "ready" } })

    get dashboard_path

    assert_response :success
    assert_select "[data-testid='ready-for-merge'][href=?] strong", activity_path(state: "ready"), text: "1"
    assert_select "tr[data-testid='activity-#{ready.public_id}'][data-stage='ready_for_merge']"
    get activity_path(state: "ready")
    assert_select "tbody tr", count: 1
    assert_select "tbody tr[data-testid='activity-#{ready.public_id}']"
  end

  test "monitoring is available before a repository is connected" do
    project = Project.create!(organization: @organization, created_by: @user, name: "Unconnected")

    get project_path(project, tab: "monitoring")

    assert_response :success
    assert_select "[data-testid='repository-monitoring']", text: /No repository connected/
    assert_select "[data-testid='observation-status']", count: 0
  end

  test "project sections retain addressable navigation and member restrictions" do
    get project_path(@project, tab: "notifications")
    assert_response :success
    assert_select "section[aria-label='Notifications']:not([hidden])"
    assert_select ".tabs a[aria-current='page']", text: "Notifications"
    assert_select ".tabs a", text: "Credentials", count: 0
    get project_path(@project, tab: "unknown")
    assert_select "section[aria-label='Project overview']:not([hidden])"
    get project_path(@foreign_project)
    assert_response :not_found

    Membership.find_by!(user: @user, organization: @organization).update!(role: "member")
    get project_path(@project, tab: "credentials")
    assert_select "input[value='Issue credential']", count: 0
    assert_select ".tabs a", text: "Settings", count: 0
  end

  test "worker fleet does not expose other organizations" do
    [ @project, @foreign_project ].each do |project|
      credential = issue_machine_login(project.created_by).login
      project.worker_sessions.create!(organization: project.organization, machine_login: credential,
        public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "#{project.name} engine",
        client_version: "1.0", last_seen_at: Time.current)
    end
    get workers_path(connectivity: "connected")
    assert_response :success
    assert_select "tbody tr", count: 1
    assert_match "Atlas engine", response.body
    assert_no_match "Private repository", response.body
    get workers_path(connectivity: "disconnected")
    assert_select "tbody tr", count: 0
  end

  private

  def create_project(organization, user, name, repository_id)
    project = Project.create!(organization: organization, created_by: user, name: name)
    project.create_repository_binding!(organization: organization, provider_repository_id: repository_id,
      owner: "example", name: "repo#{repository_id}", full_name: "example/repo#{repository_id}",
      default_branch: "main", private: true, html_url: "https://github.com/example/repo#{repository_id}")
    project
  end

  def create_task(project, number, status, kind: "issue", **attributes)
    monitor = project.resource_monitors.create!(organization: project.organization,
      repository_binding: project.repository_binding, resource_kind: kind, resource_number: number, selected: true)
    attributes = { summary: "Choose a policy", failure_code: "decision_required" }.merge(attributes) if status == "blocked"
    monitor.create_task!(project: project, repository_binding: project.repository_binding, public_id: SecureRandom.uuid, status: status, **attributes)
  end
end
