require "test_helper"

class RetiredWorkerProtocolTest < ActionDispatch::IntegrationTest
  FIXTURE = JSON.parse(File.read(File.expand_path("../fixtures/files/node_worker_retired_requests.v1.json", __dir__)))
    .fetch("requests")

  test "every retired Node worker request is rejected without authenticating or changing durable state" do
    organization, user, = create_foundation_records
    project = Project.create!(organization: organization, created_by: user, name: "Retired")
    issued = issue_machine_login(user)
    plaintext = issued.plaintext

    [ { "Authorization" => "Bearer #{plaintext}" }, {} ].each do |credentials|
      FIXTURE.each do |request|
        assert_no_difference [ -> { WorkerSession.count }, -> { Task.count }, -> { TaskAttempt.count },
          -> { NotificationIntent.count } ] do
          process request.fetch("method").downcase.to_sym, request.fetch("path"),
            params: request.fetch("body")&.to_json,
            headers: credentials.merge("Content-Type" => "application/json")
        end

        assert_response :gone, "#{request["method"]} #{request["path"]}"
        error = response.parsed_body.fetch("error")
        assert_equal "retired_protocol", error.fetch("code")
        assert_equal false, error.fetch("retryable")
        assert_nil response.headers["Set-Cookie"]
      end
    end
    assert_nil issued.login.reload.last_used_at
  end

  test "the production smoke probes cover every retired endpoint family and the current protocol stays routed" do
    families = FIXTURE.map { |request| request.fetch("path").sub(%r{\A(?:/api)?/v1/}, "").split(%r{[/?]}).first }.uniq
    probed = RetiredWorkerProtocol::PROBES.map { |_, path| path.sub(%r{\A(?:/api)?/v1/}, "").split(%r{[/?]}).first }.uniq
    assert_empty families - probed

    [ "/worker/v1/sessions", "/github/webhooks", "/v1", "/v1/projects", "/api/v1/github/webhooks" ].each do |path|
      refute RetiredWorkerProtocol::PATH.match?(path), path
    end
  end

  test "the smoke rejects an origin that still serves the retired protocol and requires healthy current workers" do
    organization, user, = create_foundation_records
    project = Project.create!(organization: organization, created_by: user, name: "Smoke")
    credential = issue_machine_login(user).login
    probe = lambda do |method, path|
      process method.downcase.to_sym, path, headers: { "Content-Type" => "application/json" }
      [ response.status, response.body ]
    end

    report = Operations::RetiredWorkerProtocolSmoke.evaluate(probe: probe)
    assert_equal "failed", report.fetch("status")
    assert_equal [ "No active worker is connected" ], report.fetch("stop_conditions")
    assert report.fetch("retired_protocol").all? { |entry| entry.fetch("rejected") }

    worker = WorkerSession.create!(organization: organization, project: project, machine_login: credential,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
      client_name: "dirigent-go", client_version: "1.0.0", health_state: "idle", last_seen_at: Time.current)
    WorkerSession.create!(organization: organization, project: project, machine_login: credential,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
      client_name: "dirigent-go", client_version: "1.0.0", health_state: "degraded", last_seen_at: 1.hour.ago)
    assert_equal "passed", Operations::RetiredWorkerProtocolSmoke.evaluate(probe: probe).fetch("status")

    worker.update!(health_state: "degraded")
    assert_includes Operations::RetiredWorkerProtocolSmoke.evaluate(probe: probe).fetch("stop_conditions"),
      "Active worker #{worker.public_id} is not healthy on the current protocol"

    worker.update!(health_state: "busy")
    served = ->(_method, _path) { [ 200, "{}" ] }
    report = Operations::RetiredWorkerProtocolSmoke.evaluate(probe: served)
    assert_equal RetiredWorkerProtocol::PROBES.length, report.fetch("stop_conditions").length
  end
end
