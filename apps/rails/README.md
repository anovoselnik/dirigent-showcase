# Dirigent Rails coordinator

This application is the Rails coordinator and server-rendered browser product.
It contains production tracer slices for durable browser sessions, organization
status, GitHub-backed project creation, machine logins, authenticated
worker session/health reporting, and recoverable Solid Queue execution.

## Versions

- Ruby 4.0.6 (the repository `.ruby-version` and the production image)
- Rails 8.1.3.1 (`Gemfile` and `Gemfile.lock`)
- PostgreSQL for application data and Action Cable
- Solid Queue 1.7.0 in a separate PostgreSQL database
- Committee 5.6.3 for OpenAPI request and response validation

## Local setup

```bash
bundle install
bin/rails db:prepare
bin/rails server
```

Run jobs as a separate role from the same checkout:

```bash
bin/jobs
```

The default local databases are `dirigent_development` and
`dirigent_queue_development`. Override them with `DATABASE_URL` and
`QUEUE_DATABASE_URL`.

## Verification

```bash
bin/rails test
bin/rails test:system
bin/rails worker_contract:validate
test/operations/solid_queue_restart_test.sh
../../scripts/generate-worker-client.sh
(cd ../worker && go test ./...)
../../scripts/test-worker-rails-seam.sh
```

System tests run in three processes, each with its own Capybara server and
databases; `PARALLEL_WORKERS` overrides the count. The system tests that
drive the Go worker share one test binary, cached under `tmp/cache/worker-test` until the
worker source or Go toolchain changes.

The seam script runs the Go worker against a local Rails server and exercises setup, ownership, handoff and recovery.
