module RepositoryEvents
  class Record
    Result = Data.define(:repository_event, :resource_monitor, :advanced)

    def self.call(repository_binding:, source:, event_type:, action:, resource_kind:, resource_number:,
      head_sha:, metadata:)
      repository_binding.project.with_lock do
        event = RepositoryEvent.create!(
          source: source,
          event_type: event_type,
          action: action,
          resource_kind: resource_kind,
          resource_number: resource_number,
          head_sha: head_sha,
          metadata: metadata
        )
        monitor = Observe.call(
          repository_binding: repository_binding,
          resource_kind: resource_kind,
          resource_number: resource_number,
          repository_event: event
        )
        advanced = event.repository_event_fanouts.exists?
        event.destroy! unless advanced
        Result.new(repository_event: event, resource_monitor: monitor, advanced: advanced)
      end
    end
  end
end
