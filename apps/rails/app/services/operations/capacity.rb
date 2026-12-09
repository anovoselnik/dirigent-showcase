module Operations
  # Rails process and database connection budget. Workers hold no long-lived
  # requests; each call is a bounded task-control, report or heartbeat request.
  class Capacity
    def self.snapshot(web_processes:, web_threads:, job_processes:, job_threads:,
      database_max_connections:, database_headroom:, application_pool: web_threads, queue_pool: job_threads)
      process_count = web_processes + job_processes
      application_connections = process_count * application_pool
      queue_connections = process_count * queue_pool
      connection_headroom = database_max_connections - database_headroom - application_connections - queue_connections

      {
        web_processes: web_processes,
        web_threads: web_threads,
        job_processes: job_processes,
        job_threads: job_threads,
        application_pool: application_pool,
        queue_pool: queue_pool,
        application_connections: application_connections,
        queue_connections: queue_connections,
        database_max_connections: database_max_connections,
        database_headroom: database_headroom,
        connection_headroom: connection_headroom,
        valid: connection_headroom >= 0
      }
    end

    def self.from_environment
      snapshot(
        web_processes: integer("WEB_CONCURRENCY", 1),
        web_threads: integer("RAILS_MAX_THREADS", 5),
        job_processes: integer("JOB_CONCURRENCY", 1),
        job_threads: integer("JOB_THREADS", 3),
        database_max_connections: integer("DATABASE_MAX_CONNECTIONS", 100),
        database_headroom: integer("DATABASE_CONNECTION_HEADROOM", 20),
        application_pool: integer("APPLICATION_DATABASE_POOL", integer("RAILS_MAX_THREADS", 5)),
        queue_pool: integer("QUEUE_DATABASE_POOL", integer("JOB_THREADS", 3))
      )
    end

    def self.integer(name, default)
      value = Integer(ENV.fetch(name, default.to_s), 10)
      raise ArgumentError, "#{name} must be positive" unless value.positive?

      value
    end
    private_class_method :integer
  end
end
