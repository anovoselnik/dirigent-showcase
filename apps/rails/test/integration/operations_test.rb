require "test_helper"

class OperationsTest < ActionDispatch::IntegrationTest
  include ActiveJob::TestHelper

  test "liveness and dependency-aware readiness are separate" do
    get rails_health_check_path
    assert_response :success

    get readiness_path
    assert_response :success
    assert_equal "application/json", response.media_type
    assert_equal({
      "status" => "ready",
      "checks" => {
        "application_database" => {
          "status" => "ok", "schema" => "current", "persistence" => "writable"
        },
        "queue_database" => {
          "status" => "ok", "schema" => "current", "persistence" => "writable"
        }
      }
    }, response.parsed_body)
  end

  test "a missed no-op wake is discovered and executes exactly once" do
    _organization, _user, organization_status = create_foundation_records
    command = NoopCommand.create!(organization_status: organization_status)

    assert_enqueued_with(job: NoopCommandJob, args: [ command.id ]) do
      SweepDueNoopCommandsJob.perform_now
    end

    perform_enqueued_jobs
    NoopCommandJob.perform_now(command.id)

    assert_predicate command.reload, :completed?
    assert_equal 1, command.executions_count
    assert_equal "ready", organization_status.reload.state
  end

  test "readiness rejects a missing durable application table" do
    connection = ActiveRecord::Base.connection
    connection.rename_table(:noop_commands, :readiness_missing_noop_commands)
    begin
      get readiness_path
    ensure
      connection.rename_table(:readiness_missing_noop_commands, :noop_commands)
    end

    assert_response :service_unavailable
    assert_equal "schema", response.parsed_body.dig("checks", "application_database", "reason")
    assert_equal [ "noop_commands" ], response.parsed_body.dig("checks", "application_database", "missing_tables")
  end

  test "readiness includes GitHub integration and project tables" do
    connection = ActiveRecord::Base.connection
    connection.rename_table(:github_connections, :readiness_missing_github_connections)
    begin
      get readiness_path
    ensure
      connection.rename_table(:readiness_missing_github_connections, :github_connections)
    end

    assert_response :service_unavailable
    assert_equal "schema", response.parsed_body.dig("checks", "application_database", "reason")
    assert_equal [ "github_connections" ], response.parsed_body.dig("checks", "application_database", "missing_tables")
  end

  test "readiness includes durable webhook tables" do
    connection = ActiveRecord::Base.connection
    connection.rename_table(:repository_event_fanouts, :readiness_missing_repository_event_fanouts)
    begin
      get readiness_path
    ensure
      connection.rename_table(:readiness_missing_repository_event_fanouts, :repository_event_fanouts)
    end

    assert_response :service_unavailable
    assert_equal "schema", response.parsed_body.dig("checks", "application_database", "reason")
    assert_equal [ "repository_event_fanouts" ], response.parsed_body.dig(
      "checks", "application_database", "missing_tables"
    )
  end

  test "readiness includes durable task records" do
    connection = ActiveRecord::Base.connection
    connection.rename_table(:task_attempts, :readiness_missing_task_attempts)
    begin
      get readiness_path
    ensure
      connection.rename_table(:readiness_missing_task_attempts, :task_attempts)
    end

    assert_response :service_unavailable
    assert_equal "schema", response.parsed_body.dig("checks", "application_database", "reason")
    assert_equal [ "task_attempts" ], response.parsed_body.dig(
      "checks", "application_database", "missing_tables"
    )
  end
end
