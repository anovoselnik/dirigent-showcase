require "application_system_test_case"

class ProjectOperationsTest < ApplicationSystemTestCase
  test "branch update settings retain clear controls on desktop and mobile" do
    organization, admin, = create_foundation_records
    project = Project.create!(organization: organization, created_by: admin, name: "Branch update preview")
    project.create_repository_binding!(organization: organization, provider_repository_id: "13101", owner: "Acme", name: "Preview", full_name: "Acme/Preview", normalized_full_name: "acme/preview", default_branch: "main", private: false, html_url: "https://github.com/Acme/Preview")
    sign_in(admin, organization)
    visit edit_project_path(project)
    select "Automatic", from: "Development mode"
    select "Rebase onto target", from: "Branch update strategy"
    select "AI agent", from: "Conflict resolution"
    fill_in "Maximum conflict attempts", with: "3"
    fill_in "Conflict time limit per attempt (seconds)", with: "600"
    fill_in "PR branches owned by Dirigent", with: "131"
    click_on "Save configuration"
    assert_text "Project configuration updated."
    assert_equal "automatic", project.reload.development_mode
    assert_equal "rebase", project.reload.branch_update_strategy
    assert_equal [ 131 ], Effects::BranchUpdatePolicy.effective(project)["owned_pull_requests"]
    page.scroll_to(find_field("Development mode").find(:xpath, "ancestor::fieldset"), align: :top)
    page.save_screenshot(Rails.root.join("tmp/screenshots/project-development-desktop.png"))
    page.current_window.resize_to(390, 844)
    page.scroll_to(find_field("Development mode").find(:xpath, "ancestor::fieldset"), align: :top)
    page.save_screenshot(Rails.root.join("tmp/screenshots/project-development-mobile.png"))
    assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, page.evaluate_script("window.innerWidth")
    assert_equal "rebase", find_field("Branch update strategy").value
  end

  test "configuration errors receive focus and an administrator requests fresh tasks" do
    organization, admin, = create_foundation_records
    project = Project.create!(organization: organization, created_by: admin, name: "Browser flows")
    binding = project.create_repository_binding!(
      organization: organization,
      provider_repository_id: "6810",
      owner: "Acme",
      name: "Browser-flows",
      full_name: "Acme/Browser-flows",
      normalized_full_name: "acme/browser-flows",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Browser-flows"
    )
    monitor = ResourceMonitor.create!(
      organization: organization,
      project: project,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 68
    )
    task = monitor.create_task!(project: project, repository_binding: binding, public_id: SecureRandom.uuid,
      status: "deferred", summary: "Waiting for checks", next_check_at: 5.minutes.from_now, retry_count: 1)
    sign_in(admin, organization)

    visit project_path(project)
    click_on "Configure project"
    within "turbo-frame#project_configuration" do
      assert_button "Save configuration"
    end
    fill_in "Project name", with: " "
    click_on "Save configuration"

    assert_text "Configuration could not be saved"
    assert_selector "[role='alert']:focus"
    assert_field "Project name", with: " "

    fill_in "Project name", with: "Browser control plane"
    click_on "Save configuration"
    assert_text "Project configuration updated."
    within "turbo-frame#project_configuration" do
      click_link "Cancel", exact: true
    end

    assert_no_link "Work history"
    page.current_window.resize_to(390, 844)
    click_on "Request fresh tasks"
    assert_text "Fresh tasks requested."
    assert_text "Operator requested a fresh task"
    assert task.reload.request_id
    assert_equal [ "deferred", 0 ], [ task.status, task.retry_count ]
    assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=,
      page.evaluate_script("window.innerWidth")
  end

  test "broadcast refreshes neither interrupt a fresh task request nor remove its confirmation" do
    organization, admin, = create_foundation_records
    project = Project.create!(organization: organization, created_by: admin, name: "Refreshing tasks")
    binding = project.create_repository_binding!(
      organization: organization,
      provider_repository_id: "6812",
      owner: "Acme",
      name: "Refreshing-tasks",
      full_name: "Acme/Refreshing-tasks",
      normalized_full_name: "acme/refreshing-tasks",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Refreshing-tasks"
    )
    monitor = project.resource_monitors.create!(
      organization: organization,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 69
    )
    task = monitor.create_task!(project: project, repository_binding: binding, public_id: SecureRandom.uuid,
      status: "deferred", summary: "Waiting for checks", next_check_at: 5.minutes.from_now, retry_count: 1)
    sign_in(admin, organization)

    # A change made elsewhere refreshes the page while the request is in flight.
    visit project_path(project)
    page.execute_script(<<~JS)
      Turbo.session.pageRefreshDebouncePeriod = 0;
      addEventListener("turbo:submit-start", () => {
        document.body.insertAdjacentHTML("beforeend", '<turbo-stream action="refresh"></turbo-stream>');
      }, { once: true });
    JS
    click_on "Request fresh tasks"
    assert_text "Fresh tasks requested."
    assert_text "Waiting: Operator requested a fresh task"

    # A change made elsewhere refreshes the page after the confirmation is shown.
    visit project_path(project)
    connect_turbo_cable_stream_sources
    click_on "Request fresh tasks"
    assert_text "Fresh tasks requested."
    assert_no_selector "html[aria-busy]"
    connect_turbo_cable_stream_sources
    task.reload.update!(summary: "Checks finished on the latest head")
    assert_text "Waiting: Checks finished on the latest head"
    assert_text "Fresh tasks requested."
  end

  test "worker and task views recover current durable state after reconnect" do
    organization, admin, = create_foundation_records(email: "reconnect68@example.com", slug: "reconnect68")
    project = Project.create!(organization: organization, created_by: admin, name: "Reconnect")
    binding = project.create_repository_binding!(
      organization: organization,
      provider_repository_id: "6811",
      owner: "Acme",
      name: "Reconnect",
      full_name: "Acme/Reconnect",
      normalized_full_name: "acme/reconnect",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Reconnect"
    )
    credential = issue_machine_login(admin).login
    worker = project.worker_sessions.create!(
      organization: organization,
      machine_login: credential,
      public_id: SecureRandom.uuid,
      engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "reconnect-engine",
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
      client_name: "reconnect-engine",
      client_version: "0.4.0",
      health_state: "idle",
      last_seen_at: Time.current
    )
    monitor = project.resource_monitors.create!(
      organization: organization,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 68
    )
    task = monitor.create_task!(project: project, repository_binding: binding, public_id: SecureRandom.uuid, status: "running")
    sign_in(admin, organization)

    visit project_workers_path(project)
    connect_turbo_cable_stream_sources
    worker.update!(health_state: "degraded", last_seen_at: Time.current)
    assert_text "Degraded"
    refresh
    assert_text "Degraded"

    visit project_path(project)
    connect_turbo_cable_stream_sources
    task.update!(status: "deferred", summary: "Reconnect fixture", next_check_at: 5.minutes.from_now)
    assert_text "Reconnect fixture"
    refresh
    assert_text "Reconnect fixture"
  end

  test "an administrator opens a worker engine from the list and reaches ownership transfer" do
    organization, admin, = create_foundation_records(email: "handoff416@example.com", slug: "handoff416")
    project = Project.create!(organization: organization, created_by: admin, name: "Handoff")
    workers = 22.times.map do |index|
      project.worker_sessions.create!(
        organization: organization,
        machine_login: issue_machine_login(admin).login,
        public_id: SecureRandom.uuid,
        engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "handoff-engine-#{index}",
        protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
        client_name: "handoff-engine-#{index}",
        client_version: "0.4.0",
        health_state: "idle",
        last_seen_at: index == 21 ? 1.day.ago : index.seconds.ago
      )
    end
    owner = workers.first
    stale = workers.last
    project.update_columns(execution_session_id: owner.id)
    sign_in(admin, organization)

    visit project_workers_path(project)
    within("turbo-frame#workers") { click_on "Next" }
    assert_text "Page 2"
    assert_current_path project_workers_path(project)
    within("turbo-frame#workers") { click_on "Previous" }
    assert_text "Page 1"
    select "Disconnected", from: "Connectivity"
    click_on "Apply filter"
    assert_selector "turbo-frame#workers [data-testid='worker-#{stale.public_id}']"
    assert_no_selector "[data-testid='worker-#{owner.public_id}']"
    assert_current_path project_workers_path(project)
    select "All worker engines", from: "Connectivity"
    click_on "Apply filter"
    assert_selector "turbo-frame#workers [data-testid='worker-#{owner.public_id}']"

    within("turbo-frame#workers") { click_link owner.client_name, exact: true }

    assert_current_path project_worker_path(project, owner)
    assert_no_text "Content missing"
    within("[data-testid='worker-detail']") do
      assert_selector "h2", text: "Ownership transfer"
      assert_button "Revoke tokens and release ownership"
    end
    go_back
    assert_current_path project_workers_path(project)
    assert_selector "turbo-frame#workers"
  end

  private

  def sign_in(user, organization)
    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    assert_current_path dashboard_path
  end
end
