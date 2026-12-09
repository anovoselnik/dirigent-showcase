module Dependencies
  # Configured links are project policy. The worker evaluates prerequisites
  # against current GitHub facts; Rails projects its task reports.
  class Graph
    MAX_EDGES = 200

    def initialize(project)
      @project = project
      @edges = project.resource_dependencies.includes(prerequisite: :task, dependent: :task).to_a
      @monitors = @edges.flat_map { |edge| [ edge.prerequisite, edge.dependent ] }.index_by(&:id)
      @incoming = @edges.group_by(&:dependent_id)
      @outgoing = @edges.group_by(&:prerequisite_id)
      @positions = {}
    end

    def self.check_cycles!(links)
      raise Links::Invalid, "At most #{MAX_EDGES} graph links are supported" if links.length > MAX_EDGES
      outgoing = links.group_by { |link| link.fetch("prerequisite").values_at("kind", "number") }
      visited, active = {}, {}
      visit = lambda do |node|
        raise Links::Invalid, "Dependency cycle through #{node.join(':')}" if active[node]
        return if visited[node]
        active[node] = true
        Array(outgoing[node]).each { |link| visit.call(link.fetch("dependent").values_at("kind", "number")) }
        active.delete(node)
        visited[node] = true
      end
      outgoing.each_key { |node| visit.call(node) }
    end

    # Waiting dependents reported by the worker, for health and the command center.
    def self.status(project)
      graph = new(project)
      graph.waiting.first(10).map do |monitor|
        "#{monitor.resource_kind}:#{monitor.resource_number} (position #{graph.position(monitor.id)}): #{monitor.task.summary}"
      end.join("; ").truncate(2000)
    end

    def context(monitor)
      prerequisites = Array(@incoming[monitor.id]).map do |edge|
        resource(edge.prerequisite).merge("policy" => edge.policy)
      end
      { "position" => position(monitor.id), "prerequisites" => prerequisites,
        "descendants" => descendants(monitor.id).map { |id| resource(@monitors.fetch(id)) } }
    end

    # Dependents whose worker report says they wait for a prerequisite. The
    # worker, not Rails, decides whether a prerequisite is satisfied.
    def waiting
      @incoming.keys.sort.map { |id| @monitors.fetch(id) }.select do |monitor|
        monitor.task&.status == "deferred" && monitor.task.summary.to_s.match?(/prerequisite/i)
      end
    end

    def descendants(id)
      result, pending = [], [ id ]
      until pending.empty?
        Array(@outgoing[pending.shift]).each do |edge|
          next if result.include?(edge.dependent_id)
          result << edge.dependent_id
          pending << edge.dependent_id
        end
      end
      result
    end

    def position(id)
      incoming = Array(@incoming[id])
      @positions[id] ||= incoming.empty? ? 1 : incoming.map { |edge| position(edge.prerequisite_id) + 1 }.max
    end

    private

    def resource(monitor)
      { "kind" => monitor.resource_kind, "number" => monitor.resource_number }
    end
  end
end
