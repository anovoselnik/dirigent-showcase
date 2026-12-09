module WorkerContract
  # The session no longer owns execution or uses the current project policy.
  class IncompatibleSession < StandardError; end
end
