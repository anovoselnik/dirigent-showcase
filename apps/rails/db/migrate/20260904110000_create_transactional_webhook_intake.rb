class CreateTransactionalWebhookIntake < ActiveRecord::Migration[8.1]
  def change
    create_table :github_webhook_deliveries do |t|
      t.string :provider, null: false, default: "github"
      t.string :provider_delivery_id, null: false
      t.string :event_type, null: false
      t.string :action
      t.string :provider_repository_id
      t.string :repository_full_name
      t.string :status, null: false, default: "processing"
      t.string :ignored_reason
      t.integer :events_count, null: false, default: 0
      t.integer :fanouts_count, null: false, default: 0
      t.datetime :received_at, null: false, default: -> { "CURRENT_TIMESTAMP" }
      t.timestamps

      t.check_constraint "provider = 'github'", name: "github_webhook_deliveries_provider"
      t.check_constraint "status IN ('processing', 'accepted', 'ignored')",
        name: "github_webhook_deliveries_status"
      t.check_constraint "char_length(provider_delivery_id) BETWEEN 1 AND 100",
        name: "github_webhook_deliveries_bounded_delivery_id"
      t.check_constraint "char_length(event_type) BETWEEN 1 AND 100",
        name: "github_webhook_deliveries_bounded_event_type"
      t.check_constraint "action IS NULL OR char_length(action) <= 100",
        name: "github_webhook_deliveries_bounded_action"
      t.check_constraint "provider_repository_id IS NULL OR char_length(provider_repository_id) <= 100",
        name: "github_webhook_deliveries_bounded_repository_id"
      t.check_constraint "repository_full_name IS NULL OR char_length(repository_full_name) <= 255",
        name: "github_webhook_deliveries_bounded_repository_name"
      t.check_constraint "ignored_reason IS NULL OR char_length(ignored_reason) <= 255",
        name: "github_webhook_deliveries_bounded_reason"
      t.check_constraint "events_count >= 0 AND fanouts_count >= 0",
        name: "github_webhook_deliveries_nonnegative_counts"
    end
    add_index :github_webhook_deliveries, %i[provider provider_delivery_id], unique: true,
      name: "index_github_deliveries_on_provider_delivery"
    add_index :github_webhook_deliveries, %i[status received_at]
    add_index :github_webhook_deliveries, %i[provider_repository_id received_at]

    create_table :repository_events do |t|
      t.references :github_webhook_delivery, null: true, foreign_key: { on_delete: :cascade },
        index: false
      t.string :source, null: false
      t.string :event_type, null: false
      t.string :action
      t.string :resource_kind, null: false
      t.bigint :resource_number
      t.string :head_sha
      t.jsonb :metadata, null: false, default: {}
      t.timestamps

      t.check_constraint "resource_kind IN ('repository', 'issue', 'pull_request')",
        name: "repository_events_resource_kind"
      t.check_constraint "((source = 'webhook' AND github_webhook_delivery_id IS NOT NULL) OR " \
        "(source = 'poll' AND github_webhook_delivery_id IS NULL))",
        name: "repository_events_source"
      t.check_constraint "((resource_kind = 'repository' AND resource_number IS NULL) OR " \
        "(resource_kind IN ('issue', 'pull_request') AND resource_number > 0))",
        name: "repository_events_resource_identity"
      t.check_constraint "jsonb_typeof(metadata) = 'object'", name: "repository_events_metadata_object"
      t.check_constraint "char_length(event_type) BETWEEN 1 AND 100",
        name: "repository_events_bounded_event_type"
      t.check_constraint "action IS NULL OR char_length(action) <= 100",
        name: "repository_events_bounded_action"
      t.check_constraint "head_sha IS NULL OR char_length(head_sha) <= 64",
        name: "repository_events_bounded_head_sha"
    end
    add_index :repository_events, :github_webhook_delivery_id,
      name: "index_repository_events_on_delivery"

    add_index :repository_bindings, %i[organization_id project_id id], unique: true,
      name: "index_repository_bindings_on_org_project_id"

    create_table :resource_monitors do |t|
      t.references :organization, null: false, foreign_key: { on_delete: :cascade }
      t.references :project, null: false, foreign_key: { on_delete: :cascade }
      t.references :repository_binding, null: false, foreign_key: { on_delete: :cascade }
      t.string :resource_kind, null: false
      t.bigint :resource_number
      t.bigint :requested_generation, null: false, default: 0
      t.bigint :woken_generation, null: false, default: 0
      t.bigint :processed_generation, null: false, default: 0
      t.string :last_request_source
      t.datetime :last_requested_at
      t.timestamps

      t.check_constraint "resource_kind IN ('repository', 'issue', 'pull_request')",
        name: "resource_monitors_kind"
      t.check_constraint "((resource_kind = 'repository' AND resource_number IS NULL) OR " \
        "(resource_kind IN ('issue', 'pull_request') AND resource_number > 0))",
        name: "resource_monitors_identity"
      t.check_constraint "requested_generation >= 0 AND woken_generation >= 0 AND " \
        "processed_generation >= 0 AND woken_generation <= requested_generation AND " \
        "processed_generation <= requested_generation",
        name: "resource_monitors_generation_order"
      t.check_constraint "last_request_source IS NULL OR last_request_source IN ('webhook', 'poll')",
        name: "resource_monitors_request_source"
    end
    add_index :resource_monitors,
      "repository_binding_id, resource_kind, COALESCE(resource_number, 0)",
      unique: true,
      name: "index_resource_monitors_on_binding_identity"
    add_index :resource_monitors, %i[organization_id project_id id], unique: true,
      name: "index_resource_monitors_on_org_project_id"
    add_index :resource_monitors, %i[woken_generation requested_generation],
      name: "index_resource_monitors_pending_wake"
    add_foreign_key :resource_monitors, :repository_bindings,
      column: %i[organization_id project_id repository_binding_id],
      primary_key: %i[organization_id project_id id],
      name: "resource_monitors_binding_tenant_fk",
      on_delete: :cascade

    create_table :repository_event_fanouts do |t|
      t.references :repository_event, null: false, foreign_key: { on_delete: :cascade }
      t.references :resource_monitor, null: false, foreign_key: { on_delete: :cascade }
      t.bigint :requested_generation, null: false
      t.timestamps

      t.check_constraint "requested_generation > 0",
        name: "repository_event_fanouts_positive_generation"
    end
    add_index :repository_event_fanouts, %i[repository_event_id resource_monitor_id],
      unique: true,
      name: "index_repository_event_fanouts_on_event_resource"
  end
end
