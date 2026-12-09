# The Node worker's machine protocol, served directly at /v1 and through the
# retired SPA proxy at /api/v1. Rails answers it with an explicit rejection so
# stranded callers fail clearly and remain visible in logs.
module RetiredWorkerProtocol
  PATH = %r{\A(?:/api)?/v1/(?:jobs|workers|events|logs|notifications|github/installation-token)(?:/|\z)}

  # One representative request per retired endpoint family.
  PROBES = [
    [ "GET", "/v1/jobs/next?wait=0&worker=retirement-smoke" ],
    [ "POST", "/v1/jobs" ],
    [ "POST", "/v1/jobs/retirement-smoke/heartbeat" ],
    [ "POST", "/v1/jobs/retirement-smoke/complete" ],
    [ "POST", "/v1/jobs/retirement-smoke/fail" ],
    [ "POST", "/v1/workers/register" ],
    [ "POST", "/v1/workers/heartbeat" ],
    [ "POST", "/v1/events/batch" ],
    [ "POST", "/v1/logs/batch" ],
    [ "POST", "/v1/notifications/pr-merge-ready" ],
    [ "POST", "/v1/github/installation-token" ],
    [ "POST", "/api/v1/workers/heartbeat" ]
  ].freeze

  ERROR_CODE = "retired_protocol".freeze

  def self.matches?(request)
    PATH.match?(request.path)
  end
end
