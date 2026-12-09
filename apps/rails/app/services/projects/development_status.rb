module Projects
  module DevelopmentStatus
    BLOCKERS = {
      "none" => "Prerequisites available; authority and current head checked before each effect.",
      "paused" => "Paused; resume the worker to start new tasks.",
      "care_skill_missing" => "Care skill unavailable; restore the configured trusted skill binding.",
      "maintenance_evidence_missing" => "Maintenance evidence missing; complete the documented explicit-adoption validation.",
      "execution_unavailable" => "Executor unavailable; run dirigent doctor locally and restart."
    }.freeze

    def self.execution(worker)
      return "Ownership transfer in progress; this run cannot execute. Resolve its transfer blocker before starting another machine." if worker.transfer_started_at? && !worker.released_at?
      return "Status stale; reconnect the worker to refresh prerequisites." unless worker.connectivity_state == "connected" && worker.development_policy_current?
      BLOCKERS.fetch(worker.execution_blocker, "Execution prerequisites not yet reported; connect an updated worker.")
    end

    def self.call(project)
      case project.development_mode
      when "automatic"
        "Automatic development: eligible issues can be implemented and published; watched same-repository PR branches receive CI repair, review and configured branch updates. Final merge is yours."
      when "supervised"
        "Supervised development: publication requires local confirmation. Automatic PR maintenance is unavailable; an administrator can select Automatic development in project settings."
      when "observation_only"
        "Observation only: publication and maintenance are disabled by project authority. An administrator can change Development mode in project settings."
      else
        "Unsupported development mode. Update the project configuration before reconnecting a worker."
      end
    end
  end
end
