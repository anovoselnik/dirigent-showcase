# Run explicitly with bin/rails runner db/preview_seeds.rb. No remote calls or jobs.
# Keep screenshot fixtures isolated from an operator's normal development data.
unless Rails.env.development? && ActiveRecord::Base.connection_db_config.database.start_with?("dirigent_retro_")
  abort "Preview records require development and a database named dirigent_retro_*."
end
ActiveJob::Base.queue_adapter = :test

ApplicationRecord.transaction do
  organization = Organization.find_or_create_by!(slug: "northstar-demo") { |record| record.name = "Northstar Studio" }
  user = User.find_or_initialize_by(email_address: "alex@example.test")
  user.password = "night-shift-preview"
  user.save!
  Membership.find_or_create_by!(organization: organization, user: user) { |record| record.role = "admin" }
  status = organization.organization_status || organization.build_organization_status
  status.update!(state: "ready", detail: "Repository events are being coordinated.")
  machine_login = user.machine_logins.active.first || MachineLogin.issue!(user: user, name: "preview-laptop").first

  projects = %w[Atlas Beacon Relay Fieldnotes].map.with_index do |name, index|
    project = organization.projects.find_or_create_by!(name: name) { |record| record.created_by = user }
    binding = project.repository_binding || project.build_repository_binding(organization: organization,
      provider_repository_id: "preview-#{index}", owner: "northstar", name: name.downcase,
      full_name: "northstar/#{name.downcase}", default_branch: "main", private: true,
      html_url: "https://github.com/northstar/#{name.downcase}")
    binding.update!(webhook_health: "healthy", last_webhook_at: 3.minutes.ago)
    worker = project.worker_sessions.find_or_initialize_by(client_name: %w[atlas-01 beacon-01 relay-01 fieldnotes-01][index])
    worker.assign_attributes(organization: organization, machine_login: machine_login, public_id: worker.public_id || SecureRandom.uuid,
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_version: "0.8.2",
      health_state: index == 3 ? "idle" : "busy", last_seen_at: index == 3 ? 20.minutes.ago : Time.current)
    worker.save!
    project
  end

  github = organization.github_connection || organization.build_github_connection
  github.update!(connected_by: user, account_id: "preview-github", account_login: "northstar-studio",
    access_token: "synthetic-preview-token-not-valid", scopes: %w[read:user repo])
  discord = organization.discord_connection || organization.build_discord_connection
  discord.update!(connected_by: user, account_id: "preview-discord", account_username: "alex.northstar",
    access_token: "synthetic-preview-token-not-valid", scopes: %w[identify guilds])
  target = projects.first.discord_notification_target || projects.first.build_discord_notification_target
  target.update!(organization: organization, discord_connection: discord, guild_id: "preview-guild",
    guild_name: "Northstar Studio", channel_id: "preview-channel", channel_name: "dev-handoffs",
    connected_account_id: discord.account_id)

  entries = [
    [ 0, 148, "pull_request", "Add passkey authentication", "failed", "Choose the account recovery behavior before continuing.", 2 ],
    [ 1, 92, "issue", "Support partial refunds", "failed", "Confirm how rounding should work across currencies.", 6 ],
    [ 0, 151, "pull_request", "Cache repository permissions", "leased", nil, 1 ],
    [ 2, 64, "pull_request", "Retry interrupted webhook deliveries", "waiting", "Waiting for required checks", 4 ],
    [ 0, 147, "pull_request", "Add workspace switcher", "succeeded", "Review passed. Ready for human review.", 12 ],
    [ 1, 89, "issue", "Export invoices as CSV", "leased", nil, 8 ],
    [ 3, 37, "pull_request", "Improve keyboard navigation", "succeeded", "Keyboard and focus checks passed.", 24 ],
    [ 2, 61, "issue", "Handle duplicate provider events", "queued", nil, 16 ],
    [ 0, 143, "pull_request", "Reduce notification noise", "waiting", "Waiting for a review response", 32 ],
    [ 1, 86, "pull_request", "Add invoice search", "succeeded", "Checks passed. Search is ready for review.", 46 ],
    [ 0, 140, "issue", "Make session expiry configurable", "succeeded", "Configuration and documentation updated.", 65 ],
    [ 2, 58, "pull_request", "Show delivery status", "waiting", "Waiting for provider rate limit reset", 51 ]
  ]
  entries.each do |project_index, number, kind, title, state, detail, minutes|
    project = projects[project_index]
    monitor = project.resource_monitors.find_or_initialize_by(resource_kind: kind, resource_number: number)
    monitor.assign_attributes(organization: organization, project: project, repository_binding: project.repository_binding, selected: true)
    monitor.save!
    task = monitor.task || monitor.build_task(project: project, repository_binding: project.repository_binding, public_id: SecureRandom.uuid)
    status = { "failed" => "blocked", "leased" => "running", "waiting" => "deferred", "succeeded" => "completed", "queued" => "deferred" }.fetch(state)
    outcome = state == "failed" ? { "summary" => detail, "handoff" => { "summary" => detail, "unresolved_action" => detail } } : {}
    task.assign_attributes(status: status, attempt_count: 1, summary: detail || title, outcome: outcome,
      next_check_at: state == "waiting" ? 10.minutes.from_now : nil, updated_at: minutes.minutes.ago)
    task.save!
    attempt = task.task_attempts.find_or_initialize_by(number: 1)
    attempt.assign_attributes(public_id: attempt.public_id || SecureRandom.uuid, run_id: project.worker_sessions.first.run_id || SecureRandom.uuid,
      status: status, summary: detail, started_at: (minutes + 4).minutes.ago, finished_at: status == "running" ? nil : minutes.minutes.ago)
    attempt.save!
  end
end
puts "Mock workspace ready. Sign in: alex@example.test / night-shift-preview"
