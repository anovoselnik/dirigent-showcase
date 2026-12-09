module ApplicationHelper
  def status_badge(state, label: nil)
    tone = case state.to_s
    when "connected", "healthy", "succeeded", "completed", "ready" then "success"
    when "active", "running" then "info"
    when "waiting", "pending", "queued" then "warning"
    when "failed", "disconnected", "degraded", "needs_human", "reconnect_required" then "danger"
    else "neutral"
    end
    tag.span(label || state.to_s.humanize, class: "badge badge--#{tone}")
  end

  def task_status_badge(status)
    tone = if status.attention? then "failed"
    elsif status.stage.in?(%w[ready_for_merge completed]) then "completed"
    elsif status.stage.start_with?("waiting") then "waiting"
    elsif status.stage.in?(%w[abandoned recovering fresh_retry]) then "neutral"
    else "active"
    end
    status_badge(tone, label: status.label)
  end

  RISK_TIER_REASONS = {
    "map_missing" => "the target branch has no .dirigent/risk-tiers.toml",
    "map_invalid" => "the risk tier map is invalid",
    "map_empty" => "the risk tier map lists no tiers",
    "duplicate_tier_name" => "the risk tier map names a tier more than once"
  }.freeze

  # Describes a merge-ready pull request's risk tier as the worker reported
  # it. The tier is shown here and never written to the pull request.
  def risk_tier_summary(classification)
    return unless classification.is_a?(Hash)

    lines = classification["changed_lines"].to_i
    changed = "#{lines} changed #{'line'.pluralize(lines)}"
    text = if classification["tier"].present?
      limit = classification["max_changed_lines"]
      limit_text = if limit.nil? then ""
      elsif classification["over_limit"] then " (over the tier's limit of #{limit})"
      else " (limit #{limit})"
      end
      "Risk tier #{classification["tier"]} · #{changed}#{limit_text}"
    else
      reason = RISK_TIER_REASONS.fetch(classification["reason"].to_s, "no tier applies")
      detail = classification["detail"].present? ? ": #{classification["detail"]}" : ""
      "No risk tier: #{reason}#{detail} · #{changed}"
    end
    text += " · changes Dirigent policy under .dirigent/" if classification["changes_policy"]
    commit = classification["map_commit"].to_s.first(12)
    commit.present? ? "#{text} · map at #{commit}" : text
  end

  def current_task_label(attempt)
    "#{resource_reference(attempt.task.resource_monitor)} · #{Tasks::Status.call(attempt.task).label}"
  end

  def nav_item(label, path, symbol, active:)
    link_to path, class: "nav-item #{'is-active' if active}", aria: { current: ("page" if active) } do
      tag.span(symbol, class: "nav-symbol", aria: { hidden: true }) + tag.span(label)
    end
  end

  def resource_title(monitor)
    "#{monitor.resource_kind.humanize} #{monitor.resource_number}"
  end

  def resource_reference(monitor)
    "#{monitor.resource_kind == 'pull_request' ? 'PR' : monitor.resource_kind.humanize} ##{monitor.resource_number}"
  end

  def preview_data?
    Rails.env.development? && ENV["DIRIGENT_PREVIEW_DATA"] == "1"
  end

  def project_tab?(tab)
    selected = @tab || "overview"
    selected == tab
  end

  INTEGRATION_FAILURE_MESSAGES = {
    "github_authentication_required" => "GitHub authorization expired. Reconnect GitHub.",
    "github_refresh_unavailable" => "GitHub authorization expired. Reconnect GitHub.",
    "discord_reconnect_required" => "Discord authorization expired. Reconnect Discord.",
    "discord_refresh_unavailable" => "Discord authorization expired. Reconnect Discord."
  }.freeze
  INTEGRATION_HEALTH_LABELS = {
    connected: "Connected",
    disconnected: "Disconnected",
    not_connected: "Not connected",
    reconnect_required: "Reconnect required"
  }.freeze

  def integration_connection_health(connection)
    state = connection&.integration_health_state || :not_connected
    INTEGRATION_HEALTH_LABELS.fetch(state)
  end

  def safe_integration_failure(error_code)
    INTEGRATION_FAILURE_MESSAGES.fetch(
      error_code.to_s,
      "Integration authorization failed. Reconnect this provider."
    )
  end
end
