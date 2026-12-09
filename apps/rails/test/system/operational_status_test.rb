require "application_system_test_case"

class OperationalStatusTest < ApplicationSystemTestCase
  STAGES = %w[fixing_ci waiting_for_ci needs_input failed fresh_retry completed ready_for_merge].freeze

  test "project tasks cover every durable operational stage on desktop" do
    project, user = create_operational_project
    sign_in_project(user, project)
    assert_text "No task has started."

    create_task_matrix(project, user)
    refresh

    STAGES.each { |stage| assert_selector "article[data-stage='#{stage}']" }
    assert_text "Waiting: Waiting for required checks"
    assert_text "Last error: Decision required: Choose a policy"
    assert_text "Ready for human merge"
    assert_text "local command center"
    assert_text "activity journal"
  end

  test "project tasks remain usable at a narrow viewport" do
    project, user = create_operational_project
    page.current_window.resize_to(390, 844)
    create_task_matrix(project, user)
    sign_in_project(user, project)

    STAGES.each { |stage| assert_selector "article[data-stage='#{stage}']" }
    assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=,
      page.evaluate_script("window.innerWidth")
  end

  test "a committed handoff appears live and remains after a full reload" do
    project, user = create_operational_project
    sign_in_project(user, project)
    assert_turbo_cable_stream_source connected: true

    create_task(project, 646, status: "blocked", summary: "PR care needs human attention",
      outcome: { "handoff" => { "summary" => "Live handoff", "unresolved_action" => "Live handoff for the operator" } })

    assert_text "Needs input: Live handoff for the operator"
    refresh
    assert_text "Needs input: Live handoff for the operator"
    assert_selector "article[data-stage='needs_input'][data-readiness='blocked']"
  end

  test "lifecycle and actionable authority remain readable at supported sizes" do
    project, user = create_operational_project
    project.update!(development_mode: "observation_only")
    worker, active = create_task_matrix(project, user)
    worker.update!(development_mode: project.development_mode, development_policy_version: project.development_policy_version, execution_blocker: "care_skill_missing")
    sign_in_project(user, project)
    [ [ 1280, 900 ], [ 390, 844 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit project_path(project)
      assert_selector "article[data-task-id='#{active.task.public_id}']", text: /Fixing CI/
      assert_text "publication and maintenance are disabled"
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, page.evaluate_script("window.innerWidth")
      visit project_worker_path(project, worker)
      assert_text "Connected"
      assert_text "PR #640 — Fixing CI"
      assert_text "restore the configured trusted skill binding"
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, page.evaluate_script("window.innerWidth")
    end
    worker.update!(last_seen_at: 3.minutes.ago)
    refresh
    assert_text "Status is stale"
    worker.update!(last_seen_at: Time.current, execution_blocker: "none", lifecycle_tasks: [ { attempt_id: active.public_id, stage: "rebasing" } ])
    refresh
    assert_text "PR #640 — Rebasing"
    assert_text "Prerequisites available"
  end

  private

  def create_operational_project
    organization, user, = create_foundation_records
    project = Project.create!(organization: organization, created_by: user, name: "Operations", development_mode: "automatic")
    project.create_repository_binding!(organization: organization, provider_repository_id: "6464", owner: "Acme", name: "Operations",
      full_name: "Acme/Operations", normalized_full_name: "acme/operations", default_branch: "main", private: true, html_url: "https://github.com/Acme/Operations")
    [ project, user ]
  end

  def sign_in_project(user, project)
    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    # The URL can change before the dashboard renders; its heading proves sign-in landed.
    assert_selector "h1", text: "Workspace overview"
    assert_current_path dashboard_path
    visit project_path(project)
    assert_selector "h1", text: project.name
  end

  def create_task_matrix(project, user)
    issued = issue_machine_login(user)
    worker = create_execution_session!(organization: project.organization, project: project, machine_login: issued.login,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "dirigent-go", client_version: "0.2.0", development_mode: project.development_mode,
      development_policy_version: project.development_policy_version, health_state: "busy", last_seen_at: Time.current)
    running = create_task(project, 640, status: "running", attempt_count: 1, summary: "pull_request #640: fixing_ci")
    active = running.task_attempts.create!(public_id: SecureRandom.uuid, run_id: worker.run_id, number: 1, status: "running", started_at: Time.current)
    worker.update!(lifecycle_tasks: [ { attempt_id: active.public_id, stage: "fixing_ci" } ])
    create_task(project, 641, status: "deferred", summary: "Waiting for required checks", next_check_at: 5.minutes.from_now,
      outcome: { "pull_request_observation" => { "checks" => { "pending" => 1 } } })
    create_task(project, 642, kind: "issue", status: "blocked", retry_count: 3, failure_code: "decision_required", summary: "Choose a policy")
    create_task(project, 643, status: "blocked", summary: "Needs a decision", outcome: { "handoff" => { "unresolved_action" => "Choose the intended API" } })
    create_task(project, 644, kind: "issue", status: "interrupted", summary: "Execution interrupted; retry from current repository facts")
    create_task(project, 645, kind: "issue", status: "completed", summary: "Implemented issue #645")
    create_task(project, 647, status: "deferred", summary: "Merge-ready at aaaaaaaaaaaa", observed_head: "a" * 40,
      outcome: { "merge_readiness" => { "decision" => "ready", "head_sha" => "a" * 40 } })
    [ worker, active ]
  end

  def create_task(project, number, kind: "pull_request", **attributes)
    monitor = ResourceMonitor.create!(organization: project.organization, project: project, repository_binding: project.repository_binding,
      resource_kind: kind, resource_number: number)
    monitor.create_task!(project: project, repository_binding: project.repository_binding, public_id: SecureRandom.uuid, **attributes)
  end
end
