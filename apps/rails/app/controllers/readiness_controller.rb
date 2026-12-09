class ReadinessController < ActionController::API
  APPLICATION_TABLES = %w[
    organizations
    users
    memberships
    browser_sessions
    organization_statuses
    noop_commands
    github_oauth_attempts
    github_connections
    projects
    repository_bindings
    github_webhook_deliveries
    repository_events
    resource_monitors
    repository_event_fanouts
    machine_logins
    worker_sessions
    controller_tokens
    tasks
    task_attempts
    publications
    resource_dependencies
    discord_connections
    discord_oauth_attempts
    discord_notification_targets
    discord_pull_request_threads
    notification_intents
  ].freeze
  WRITE_PRIVILEGES = %w[INSERT UPDATE DELETE].freeze
  QUEUE_TABLES = %w[
    solid_queue_jobs
    solid_queue_ready_executions
    solid_queue_claimed_executions
    solid_queue_blocked_executions
    solid_queue_scheduled_executions
    solid_queue_failed_executions
    solid_queue_pauses
    solid_queue_processes
    solid_queue_semaphores
    solid_queue_recurring_tasks
    solid_queue_recurring_executions
    solid_queue_batches
    solid_queue_batch_executions
  ].freeze

  def show
    checks = {
      application_database: database_check(ActiveRecord::Base, APPLICATION_TABLES, verify_migrations: true),
      queue_database: database_check(SolidQueue::Record, QUEUE_TABLES)
    }
    ready = checks.values.all? { |check| check[:status] == "ok" }

    render json: { status: ready ? "ready" : "not_ready", checks: checks },
      status: ready ? :ok : :service_unavailable
  end

  private

  def database_check(record_class, required_tables, verify_migrations: false)
    connection = record_class.connection
    connection.select_value("SELECT 1")

    missing_tables = required_tables.reject { |table| connection.data_source_exists?(table) }
    return { status: "unavailable", reason: "schema", missing_tables: missing_tables } if missing_tables.any?
    if verify_migrations && record_class.connection_pool.migration_context.needs_migration?
      return { status: "unavailable", reason: "pending_migrations" }
    end

    missing_write_privileges = required_tables.reject do |table|
      WRITE_PRIVILEGES.all? do |privilege|
        connection.select_value(
          "SELECT has_table_privilege(current_user, #{connection.quote(table)}, #{connection.quote(privilege)})"
        )
      end
    end
    if missing_write_privileges.any?
      return { status: "unavailable", reason: "persistence", missing_write_privileges: missing_write_privileges }
    end

    { status: "ok", schema: "current", persistence: "writable" }
  rescue ActiveRecord::ActiveRecordError
    { status: "unavailable" }
  end
end
