require "test_helper"

class JsonLogFormatterTest < ActiveSupport::TestCase
  test "structured production logs retain safe correlation and reject payload fields" do
    line = JsonLogFormatter.new.call("INFO", Time.utc(2026, 9, 4), nil, {
      event: "notification_delivery",
      request_id: "request-70",
      claim_id: "claim-70",
      intent_id: "intent-70",
      project_id: 70,
      parameters: { body: "private provider payload" },
      lease_token: "secret-authority"
    })

    payload = JSON.parse(line)
    assert_equal "notification_delivery", payload.fetch("event")
    assert_equal "request-70", payload.fetch("request_id")
    refute payload.key?("claim_id")
    assert_equal "intent-70", payload.fetch("intent_id")
    assert_equal 70, payload.fetch("project_id")
    refute_includes line, "private provider payload"
    refute_includes line, "secret-authority"
  end

  test "production logger leaves structured events as hashes for the formatter allowlist" do
    output = StringIO.new
    logger = ActiveSupport::Logger.new(output)
    logger.formatter = JsonLogFormatter.new
    logger.info(event: "claim_transition", request_id: "request-70", lease_token: "must-not-leak")

    assert_equal "claim_transition", JSON.parse(output.string).fetch("event")
    refute_includes output.string, "must-not-leak"
  end
end
