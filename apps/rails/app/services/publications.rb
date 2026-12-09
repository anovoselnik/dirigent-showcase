module Publications
  def self.for_monitor(project:, monitor:)
    return unless monitor.resource_kind == "pull_request" && monitor.repository_binding_id == project.repository_binding&.id
    project.publications.find_by(repository_binding_id: monitor.repository_binding_id,
      pull_request_number: monitor.resource_number, state: "published")
  end
end
