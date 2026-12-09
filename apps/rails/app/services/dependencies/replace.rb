module Dependencies
  # Keeps the projected graph in step with the project's configured links.
  class Replace
    def self.call(project:, links:)
      Project.transaction do
        project.lock!
        Graph.check_cycles!(links)
        project.resource_dependencies.delete_all
        links.each do |link|
          resources = %w[prerequisite dependent].map do |role|
            identity = link.fetch(role)
            project.resource_monitors.find_or_create_by!(resource_kind: identity.fetch("kind"), resource_number: identity.fetch("number")) do |monitor|
              monitor.organization = project.organization
              monitor.repository_binding = project.repository_binding
            end
          end
          project.resource_dependencies.create!(prerequisite: resources[0], dependent: resources[1], policy: link.fetch("policy"))
        end
      end
    end
  end
end
