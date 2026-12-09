require "json"

module Operations
  class Metrics
    Metric = Data.define(:name, :help, :type, :samples)

    def self.render(at: Time.current)
      new(at: at).render
    end

    def initialize(at:)
      @at = at
    end

    def render
      metrics.flat_map do |metric|
        [
          "# HELP #{metric.name} #{metric.help}",
          "# TYPE #{metric.name} #{metric.type}",
          *metric.samples
        ]
      end.join("\n") << "\n"
    end

    private

    attr_reader :at

    def metrics
      [
        counter("dirigent_webhook_deliveries_total", "Durable GitHub webhook deliveries by outcome.",
          counts(GithubWebhookDelivery, :status, %w[accepted ignored processing])),
        counter("dirigent_webhook_fanouts_total", "Durable project fanouts produced by accepted webhooks.",
          [ sample(GithubWebhookDelivery.sum(:fanouts_count)) ]),
        gauge("dirigent_pending_repository_hints", "Repository resources with unconsumed event hints.",
          [ sample(ResourceMonitor.where("event_cursor > consumed_event_cursor").count) ]),
        gauge("dirigent_tasks", "Durable worker tasks by reported status.",
          counts(Task, :status, Task::STATUSES)),
        gauge("dirigent_tasks_retrying", "Deferred or blocked tasks with a reported failure and retry budget.",
          [ sample(Task.where(status: %w[deferred blocked]).where.not(failure_code: nil).count) ]),
        gauge("dirigent_sweeper_recoverable_work", "Application-owned work recoverable by sweepers.",
          sweeper_samples),
        gauge("dirigent_notification_intents_ambiguous", "Notification intents requiring bounded recovery.",
          [ sample(NotificationIntent.where(state: "ambiguous").count) ]),
        gauge("dirigent_jobs", "Solid Queue jobs by bounded execution state.", queue_samples),
        gauge("dirigent_live_connections", "Live Action Cable connections in this web process.",
          [ sample(live_connections) ]),
        gauge("dirigent_provider_rate_limited", "Provider operations currently rate limited.", provider_samples),
        gauge("dirigent_database_pool_saturation_ratio", "Checked-out database connections divided by pool size.",
          database_pool_samples),
        gauge("dirigent_database_storage_bytes", "PostgreSQL database size in bytes.", database_storage_samples),
        gauge("dirigent_backup_age_seconds", "Age of the latest checksum-verified backup, or NaN when unavailable.",
          [ sample(backup_age_seconds) ])
      ]
    end

    def counter(name, help, samples)
      Metric.new(name:, help:, type: "counter", samples: prefixed(name, samples.presence || [ sample(0) ]))
    end

    def gauge(name, help, samples)
      Metric.new(name:, help:, type: "gauge", samples: prefixed(name, samples.presence || [ sample(0) ]))
    end

    def sample(value, labels = {})
      suffix = labels.empty? ? "" : "{#{labels.map { |key, item| %(#{key}="#{item}") }.join(",")}}"
      "__METRIC__#{suffix} #{numeric(value)}"
    end

    def named_sample(name, value, labels = {})
      suffix = labels.empty? ? "" : "{#{labels.map { |key, item| %(#{key}="#{item}") }.join(",")}}"
      "#{name}#{suffix} #{numeric(value)}"
    end

    def prefixed(name, samples)
      samples.map { |metric_sample| metric_sample.sub("__METRIC__", name) }
    end

    def counts(model, column, values)
      result = model.group(column).count
      values.map { |value| sample(result.fetch(value, 0), column => value) }
    end

    def sweeper_samples
      due_notifications = NotificationIntent.where(
        "state = 'pending' OR (state IN ('retrying', 'ambiguous') AND run_after <= ?)", at
      ).count
      {
        "notification" => due_notifications,
        "repository_hints" => ResourceMonitor.where("event_cursor > consumed_event_cursor").count
      }.map { |kind, count| sample(count, kind: kind) }
    end

    def queue_samples
      {
        "ready" => SolidQueue::ReadyExecution,
        "scheduled" => SolidQueue::ScheduledExecution,
        "claimed" => SolidQueue::ClaimedExecution,
        "blocked" => SolidQueue::BlockedExecution,
        "failed" => SolidQueue::FailedExecution
      }.map { |state, model| sample(model.count, state: state) }
    rescue ActiveRecord::ActiveRecordError, NameError
      [ sample(0, state: "unavailable") ]
    end

    def live_connections
      ActionCable.server.connections.size
    rescue StandardError
      0
    end

    def provider_samples
      discord = NotificationIntent.where(failure_code: "rate_limited")
        .where(state: %w[retrying failed]).count
      [ sample(discord, provider: "discord") ]
    end

    def database_pool_samples
      [
        pool_sample(ActiveRecord::Base.connection_pool, "application"),
        pool_sample(SolidQueue::Record.connection_pool, "queue")
      ]
    rescue ActiveRecord::ActiveRecordError
      [ sample("NaN", database: "unavailable") ]
    end

    def pool_sample(pool, database)
      stat = pool.stat
      ratio = stat.fetch(:size).zero? ? 0 : stat.fetch(:busy).fdiv(stat.fetch(:size))
      sample(ratio, database: database)
    end

    def database_storage_samples
      [
        sample(database_size(ActiveRecord::Base), database: "application"),
        sample(database_size(SolidQueue::Record), database: "queue")
      ]
    rescue ActiveRecord::ActiveRecordError
      [ sample("NaN", database: "unavailable") ]
    end

    def database_size(record_class)
      record_class.connection.select_value("SELECT pg_database_size(current_database())")
    end

    def backup_age_seconds
      manifest_path = ENV["BACKUP_MANIFEST_PATH"]
      return "NaN" if manifest_path.blank? || !File.file?(manifest_path)

      manifest = JSON.parse(File.read(manifest_path, 16.kilobytes))
      return "NaN" unless manifest["checksum_verified"] == true

      [ at - Time.iso8601(manifest.fetch("captured_at")), 0 ].max
    rescue JSON::ParserError, KeyError, ArgumentError
      "NaN"
    end

    def numeric(value)
      return value if value == "NaN"
      return value if value.is_a?(Integer)

      format("%.6f", value.to_f)
    end
  end
end
