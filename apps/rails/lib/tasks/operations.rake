require "json"

namespace :operations do
  desc "Validate production web, job, and database connection budgets"
  task capacity: :environment do
    snapshot = Operations::Capacity.from_environment
    puts JSON.pretty_generate(snapshot)
    abort "Production capacity budget is unsafe" unless snapshot.fetch(:valid)
  end

  desc "Confirm ORIGIN rejects the retired Node worker protocol and active workers are healthy"
  task retired_worker_protocol_smoke: :environment do
    report = Operations::RetiredWorkerProtocolSmoke.run(origin: ENV.fetch("ORIGIN"))
    puts JSON.pretty_generate(report)
    abort "Retired worker protocol smoke failed" unless report.fetch("status") == "passed"
  end

  desc "Delete expired operational history in bounded batches"
  task retention: :environment do
    puts JSON.pretty_generate(Operations::Retention.sweep)
  end
end
