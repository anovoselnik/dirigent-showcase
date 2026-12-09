module RepositoryEvents
  # Intake records hints only. The worker evaluates current GitHub eligibility.
  class Observe
    def self.call(repository_binding:, resource_kind:, resource_number:, repository_event:)
      repository_binding.project.with_lock do
        monitor = repository_binding.resource_monitors.find_or_create_by!(resource_kind: resource_kind, resource_number: resource_number) do |row|
          row.organization = repository_binding.organization
          row.project = repository_binding.project
        end
        monitor.update!(event_cursor: repository_event.id)
        repository_event.repository_event_fanouts.create!(resource_monitor: monitor)
        monitor
      end
    end
  end
end
