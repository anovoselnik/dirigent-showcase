class AllowManualReconciliationRequests < ActiveRecord::Migration[8.1]
  def change
    remove_check_constraint :repository_events, name: "repository_events_source"
    add_check_constraint :repository_events,
      "((source = 'webhook' AND github_webhook_delivery_id IS NOT NULL) OR " \
      "(source IN ('poll', 'startup', 'manual') AND github_webhook_delivery_id IS NULL))",
      name: "repository_events_source"

    remove_check_constraint :resource_monitors, name: "resource_monitors_request_source"
    add_check_constraint :resource_monitors,
      "last_request_source IS NULL OR last_request_source IN ('webhook', 'poll', 'startup', 'effect', 'manual')",
      name: "resource_monitors_request_source"
  end
end
