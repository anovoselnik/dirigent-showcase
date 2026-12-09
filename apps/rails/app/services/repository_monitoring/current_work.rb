module RepositoryMonitoring
  class CurrentWork
    MAX_AFFECTED_RESOURCES = 100

    def initialize(binding)
      @project = binding.project
      @tasks = @project.tasks
    end

    def counts
      { failed_count: @tasks.where(status: "blocked").where.not(failure_code: nil).count,
        needs_attention_count: @tasks.where(status: "blocked").count,
        dependency_blocked_count: Dependencies::Graph.new(@project).waiting.count }
    end

    def affected_resources
      @tasks.where(status: "blocked").includes(:resource_monitor).order(:id).limit(MAX_AFFECTED_RESOURCES).map do |task|
        { monitor: task.resource_monitor, task: task }
      end
    end
  end
end
