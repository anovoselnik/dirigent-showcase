module GithubWebhooks
  class Accept
    Result = Data.define(:status, :duplicate, :events_count, :fanouts_count, :ignored_reason, :monitor_ids)

    def self.call(delivery_id:, event_type:, payload:)
      new(delivery_id: delivery_id, event_type: event_type, payload: payload).call
    end

    def initialize(delivery_id:, event_type:, payload:)
      @delivery_id = delivery_id
      @event_type = event_type
      @payload = payload
    end

    def call
      normalized = Github::WebhookEventNormalizer.call(event_type: event_type, payload: payload)
      repository = normalized.repository
      action = normalized.action

      result = nil
      GithubWebhookDelivery.transaction(requires_new: true) do
        inserted = GithubWebhookDelivery.insert_all(
          [ {
            provider: "github",
            provider_delivery_id: delivery_id,
            event_type: event_type,
            action: action,
            provider_repository_id: repository.provider_id,
            repository_full_name: repository.full_name,
            status: "processing",
            received_at: Time.current,
            created_at: Time.current,
            updated_at: Time.current
          } ],
          unique_by: :index_github_deliveries_on_provider_delivery,
          returning: %w[id]
        )

        if inserted.rows.empty?
          delivery = GithubWebhookDelivery.find_by!(provider: "github", provider_delivery_id: delivery_id)
          result = result_for(delivery, duplicate: true)
          next
        end

        delivery = GithubWebhookDelivery.find(inserted.rows.first.first)
        if repository.provider_id.nil? && repository.normalized_full_name.blank?
          result = ignore(delivery, "no repository in payload")
          next
        end
        bindings = active_bindings(
          repository_id: repository.provider_id,
          normalized_full_name: repository.normalized_full_name
        )
        if bindings.empty?
          result = ignore(delivery, "no active project is bound to #{repository.full_name || repository.provider_id}")
          next
        end
        Project.where(id: bindings.map(&:project_id)).order(:id).lock.load
        bindings.each { |binding| refresh_repository_identity(binding, repository) }
        if normalized.events.empty?
          result = ignore(delivery, normalized.ignored_reason)
          next
        end

        monitor_ids = []
        fanouts_count = 0
        events_count = 0
        normalized.events.each do |event_spec|
          event = delivery.repository_events.create!(
            source: "webhook",
            event_type: event_type,
            action: action,
            resource_kind: event_spec.resource_kind,
            resource_number: event_spec.resource_number,
            head_sha: event_spec.head_sha,
            metadata: event_spec.metadata
          )
          events_count += 1
          bindings.each do |binding|
            monitor = RepositoryEvents::Observe.call(
              repository_binding: binding,
              resource_kind: event_spec.resource_kind,
              resource_number: event_spec.resource_number,
              repository_event: event
            )
            if event.repository_event_fanouts.exists?(resource_monitor: monitor)
              monitor_ids << monitor.id
              fanouts_count += 1
            end
          end
        end

        bindings.each { |binding| binding.update!(last_webhook_at: Time.current, webhook_health: "healthy") }

        delivery.update!(status: "accepted", events_count: events_count, fanouts_count: fanouts_count)
        result = result_for(delivery, duplicate: false, monitor_ids: monitor_ids.uniq)
      end
      result
    end

    private

    attr_reader :delivery_id, :event_type, :payload

    def active_bindings(repository_id:, normalized_full_name:)
      scope = RepositoryBinding.active.where(provider: "github")
      if repository_id
        scope.where(provider_repository_id: repository_id).order(:id).to_a
      else
        scope.where(normalized_full_name: normalized_full_name).order(:id).to_a
      end
    end

    def refresh_repository_identity(binding, repository)
      return if repository.full_name.blank?

      owner, name = repository.full_name.split("/", 2)
      return if owner.blank? || name.blank?

      binding.update!(
        owner: owner,
        name: name,
        full_name: repository.full_name,
        default_branch: repository.default_branch.presence || binding.default_branch
      )
    end

    def ignore(delivery, reason)
      delivery.update!(status: "ignored", ignored_reason: reason.to_s.truncate(255))
      result_for(delivery, duplicate: false)
    end

    def result_for(delivery, duplicate:, monitor_ids: [])
      Result.new(
        status: delivery.status,
        duplicate: duplicate,
        events_count: delivery.events_count,
        fanouts_count: delivery.fanouts_count,
        ignored_reason: delivery.ignored_reason,
        monitor_ids: monitor_ids
      )
    end
  end
end
