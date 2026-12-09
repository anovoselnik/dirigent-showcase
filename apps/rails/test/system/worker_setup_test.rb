require "application_system_test_case"
require "open3"
require "timeout"
require_relative "../support/worker_test_binary"

# The machine signs in once with `dirigent login`, confirmed in the browser;
# `dirigent setup` then connects the repository with no browser and no code.
class WorkerSetupTest < ApplicationSystemTestCase
  setup do
    @previous_poll_interval = MachineLoginRequest.poll_interval
    MachineLoginRequest.poll_interval = 1
  end

  teardown { MachineLoginRequest.poll_interval = @previous_poll_interval }

  test "Go setup connects the repository from the machine login without a browser" do
    exercise_setup(journey: false)
  end

  # The full release journey takes over a minute, so per-PR verification skips
  # it. CI runs it through scripts/test-worker-rails-seam.sh.
  test "automatic setup continues through a maintained PR and restart without configuration edits" do
    skip "Full journey runs with WORKER_JOURNEY_TEST=1 (scripts/test-worker-rails-seam.sh)" unless ENV["WORKER_JOURNEY_TEST"] == "1"
    exercise_setup(journey: true)
  end

  private

  # The code form opts out of Turbo, so submitting it replaces the whole
  # document. Any element lookup that races the swap can fail with an inspector
  # error Capybara does not retry, so poll the window until a new document has
  # finished loading, without touching elements of the old one.
  def submit_replacing_document(button)
    page.execute_script("window.awaitingDocumentReplacement = true")
    click_on button
    page.document.synchronize do
      replaced = begin
        page.evaluate_script("window.awaitingDocumentReplacement !== true && document.readyState === 'complete'")
      rescue Selenium::WebDriver::Error::WebDriverError
        false
      end
      raise Capybara::ExpectationNotMet, "#{button} did not load a new page" unless replaced
    end
  end

  # GitHub is the only provider replaced: the App installation and its tokens.
  def github_transport
    lambda do |method:, uri:, headers:, body:|
      if method == :delete && uri.path == "/installation/token"
        next Github::Client::Response.new(status: 204, headers: {}, body: "")
      end
      if method == :get && uri.path == "/app"
        next Github::Client::Response.new(status: 200, headers: {}, body: { slug: "dirigent", html_url: "https://github.com/apps/dirigent" }.to_json)
      end
      if method == :get && uri.path.end_with?("/installation")
        next Github::Client::Response.new(status: 200, headers: {}, body: { id: 9001 }.to_json)
      end
      request = JSON.parse(body)
      Github::Client::Response.new(status: 201, headers: {}, body: { token: "journey-controller", expires_at: 5.minutes.from_now.iso8601,
        permissions: request.fetch("permissions"), repositories: request.fetch("repository_ids").map { |id| { id: id } } }.to_json)
    end
  end

  def exercise_setup(journey:)
    previous_client = Github.client
    Github.client = Github::Client.new(app_id: "123", app_private_key: OpenSSL::PKey::RSA.new(2048).to_pem, transport: github_transport)
    organization, user, = create_foundation_records
    project = Project.create!(organization: organization, created_by: user, name: "First", development_mode: journey ? "automatic" : "observation_only")
    project.create_repository_binding!(organization: organization, provider_repository_id: "101", provider_installation_id: "9001", owner: "Acme",
      name: "First", full_name: "Acme/First", default_branch: "main", private: true, html_url: "https://github.com/Acme/First")
    visit machine_login_confirmation_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    # The URL can change before the confirmation page renders; wait for its code form.
    assert_selector "h2", text: "Enter the code from your terminal"
    assert_field "Login code"
    assert_current_path machine_login_confirmation_path
    server = Capybara.current_session.server
    environment = { "DIRIGENT_SETUP_TEST_ORIGIN" => "http://#{server.host}:#{server.port}", "DIRIGENT_JOURNEY_TEST" => journey ? "1" : "0" }
    Open3.popen2e(environment, WorkerTestBinary.path, "-test.run", "^TestLoginAndSetupRailsSeam$", "-test.v") do |input, output, worker|
      input.close unless journey
      transcript = +""
      code = Timeout.timeout(60) do
        loop do
          line = output.gets
          assert line, "Go worker ended before showing a login code: #{transcript}"
          transcript << line
          break line.split(": ").last.strip if line.start_with?("Login code: ")
        end
      end
      fill_in "Login code", with: code
      submit_replacing_document "Review login"
      assert_text "Confirm machine login"
      click_on "Sign in this machine"
      assert_text "Machine signed in"
      transcript << Timeout.timeout(180) {
        remaining = +""
        while (line = output.gets)
          remaining << line
          next unless line.start_with?("Journey event: ")

          event = JSON.parse(line.delete_prefix("Journey event: "))
          result = GithubWebhooks::Accept.call(delivery_id: SecureRandom.uuid, event_type: event.fetch("type"), payload: event.fetch("payload"))
          assert_equal "accepted", result.status, "#{event}: #{result.ignored_reason}"
          input.puts "accepted"
          input.flush
        end
        remaining
      }
      assert worker.value.success?, transcript
      assert_includes transcript, %(Connected to existing project "First" (##{project.id}) in Acme for acme/first.)
      assert_includes transcript, "No control-root changes; existing policy preserved."
      assert_equal 1, user.machine_logins.count
      assert_operator WorkerSession.where(project: project).count, :>=, 3
      assert_equal [ user.machine_logins.sole.id ], WorkerSession.where(project: project).distinct.pluck(:machine_login_id)
      assert_equal journey ? "automatic" : "observation_only", project.reload.development_mode
      if journey
        assert_includes transcript, "Journey complete:"
        evidence = JSON.parse(transcript[/^Journey evidence: (.+)$/, 1])
        assert_equal({ "publications" => 1, "repairs" => 2, "rebases" => 1, "resolved_conflicts" => 1, "promotions" => 1 },
          evidence.slice("publications", "repairs", "rebases", "resolved_conflicts", "promotions"))
        puts "Release evidence (full journey): #{evidence.to_json}"
        assert_equal 1, project.publications.where(issue_number: 48, pull_request_number: 91, state: "published").count
        care = project.tasks.joins(:resource_monitor).find_by!(resource_monitors: { resource_kind: "pull_request", resource_number: 91 })
        assert_equal 2, care.actions.count { |action| action["kind"] == "repair_pull_request" && action["state"] == "applied" }
        assert_equal 1, care.actions.count { |action| action["kind"] == "rebase_pull_request" && action["state"] == "applied" }
        assert_equal 1, care.actions.count { |action| action["kind"] == "promote_pull_request" && action["state"] == "applied" }
        assert_empty project.effect_policy.fetch("pull_requests", [])
        assert_empty project.effect_policy.fetch("shadow_evidence_sha256", "")
        ready_head = transcript[/^Journey ready head: (\h{40})$/, 1]
        assert_equal [ ready_head ], project.notification_intents.where(kind: "merge_ready").pluck(:head_sha),
          "one current-head readiness notification survives stale, replayed and repeated reports"
        assert_equal 1, project.notification_intents.count
        care.reload
        assert_equal [ ready_head, "ready" ], [ care.observed_head, care.outcome.dig("merge_readiness", "decision") ]
        visit project_path(project)
        assert_selector "article[data-task-id='#{care.public_id}'][data-readiness='ready']", text: /Ready for human merge/
      end
      refute_match(/dgm_v1_/, transcript)
    ensure
      Process.kill("TERM", worker.pid) if worker&.alive?
    end
  ensure
    Github.client = previous_client
  end
end
