require "application_system_test_case"
require "open3"
require "timeout"
require_relative "../support/worker_test_binary"

class MachineLoginTest < ApplicationSystemTestCase
  setup do
    @previous_poll_interval = MachineLoginRequest.poll_interval
    MachineLoginRequest.poll_interval = 1
  end

  teardown { MachineLoginRequest.poll_interval = @previous_poll_interval }

  test "Go login signs the machine in through browser confirmation, then logs out" do
    _, user, = create_foundation_records
    visit machine_login_confirmation_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    assert_current_path machine_login_confirmation_path
    server = Capybara.current_session.server
    environment = { "DIRIGENT_LOGIN_TEST_ORIGIN" => "http://#{server.host}:#{server.port}" }
    Open3.popen2e(environment, WorkerTestBinary.path, "-test.run", "^TestBrowserLoginRailsSeam$", "-test.v") do |input, output, worker|
      input.close
      transcript = +""
      code = Timeout.timeout(60) do
        loop do
          line = output.gets
          assert line, "Go worker ended before showing a code: #{transcript}"
          transcript << line
          break line.split(": ").last.strip if line.start_with?("Login code: ")
        end
      end
      fill_in "Login code", with: code
      click_on "Review login"
      assert_text "Confirm machine login"
      assert_text user.email_address
      page.current_window.resize_to(390, 844)
      assert_equal false, page.evaluate_script("document.documentElement.scrollWidth > window.innerWidth")
      click_on "Sign in this machine"
      assert_text "Machine signed in"
      transcript << Timeout.timeout(60) { output.read }
      assert worker.value.success?, transcript
      assert_includes transcript, "Signed in to #{environment.fetch("DIRIGENT_LOGIN_TEST_ORIGIN")} as #{user.email_address}"
      assert_includes transcript, "Administers: Acme"
      assert_includes transcript, "Already signed in to"
      assert_includes transcript, "Signed out of"
      refute_match(/dgm_v1_/, transcript)
      login = user.machine_logins.sole
      assert_not_nil login.revoked_at
      assert_not_nil login.last_used_at

      visit browser_sessions_path
      assert_text "No machines are signed in."
    ensure
      Process.kill("TERM", worker.pid) if worker&.alive?
    end
  end
end
