require "active_support/core_ext/integer/time"
require Rails.root.join("lib/json_log_formatter")
require Rails.root.join("lib/browser_origin")
require Rails.root.join("lib/marketing_host")

Rails.application.configure do
  # Settings specified here will take precedence over those in config/application.rb.

  # Code is not reloaded between requests.
  config.enable_reloading = false

  # Eager load code on boot for better performance and memory savings (ignored by Rake tasks).
  config.eager_load = true

  # Full error reports are disabled.
  config.consider_all_requests_local = false

  # Turn on fragment caching in view templates.
  config.action_controller.perform_caching = true

  # Cache assets for far-future expiry since they are all digest stamped.
  config.public_file_server.headers = { "cache-control" => "public, max-age=#{1.year.to_i}" }

  # Enable serving of images, stylesheets, and JavaScripts from an asset server.
  # config.asset_host = "http://assets.example.com"

  # Assume all access to the app is happening through a SSL-terminating reverse proxy.
  config.assume_ssl = true

  # Force all access to the app over SSL, use Strict-Transport-Security, and use secure cookies.
  config.force_ssl = true
  config.ssl_options = { redirect: { exclude: ->(request) { %w[/up /ready].include?(request.path) } } }

  # These overrides separated Rails from the legacy API while both were deployed.
  # Refuse to boot, before any database task connects, rather than ignore one.
  retired_variables = %w[RAILS_DATABASE_URL RAILS_APP_ORIGIN RAILS_GITHUB_OAUTH_REDIRECT_URI
    RAILS_DISCORD_OAUTH_REDIRECT_URI].select { |name| ENV.key?(name) }
  if retired_variables.any?
    raise "Retired environment variables are set: #{retired_variables.join(", ")}. " \
      "Move each value to the same name without the RAILS_ prefix, then unset it."
  end

  # Pages, assets, forms and Action Cable share one origin behind the TLS proxy.
  # No CORS middleware is installed; the session cookie is host-only.
  browser_origin = BrowserOrigin.parse(ENV.fetch("APP_ORIGIN", "https://dirigent.zmile.hr"))
  # The marketing host serves only the landing page; its www host and every
  # other path redirect before a cookie is read or written.
  marketing_host = MarketingHost.parse(ENV.fetch("MARKETING_ORIGIN", "https://getdirigent.com"),
    app_origin: browser_origin)
  config.middleware.insert_after ActionDispatch::SSL, MarketingHost::Redirect, marketing_host
  config.hosts = [ browser_origin.host, *marketing_host.hosts ]
  config.host_authorization = { exclude: ->(request) { %w[/up /ready].include?(request.path) } }
  config.action_cable.allowed_request_origins = [ browser_origin.origin ]
  config.session_store :cookie_store, key: "_dirigent_session", same_site: :lax, secure: true

  # Log to STDOUT with the current request id as a default log tag.
  config.log_tags = []
  structured_logger = ActiveSupport::Logger.new(STDOUT)
  structured_logger.formatter = JsonLogFormatter.new
  config.logger = structured_logger

  # Change to "debug" to log everything (including potentially personally-identifiable information!).
  config.log_level = ENV.fetch("RAILS_LOG_LEVEL", "info")

  # Prevent health checks from clogging up the logs.
  config.silence_healthcheck_path = %r{\A/(?:up|ready|metrics)\z}

  # Don't log any deprecations.
  config.active_support.report_deprecations = false

  # Replace the default in-process memory cache store with a durable alternative.
  # config.cache_store = :mem_cache_store

  # Replace the default in-process and non-durable queuing backend for Active Job.
  config.active_job.queue_adapter = :solid_queue
  config.solid_queue.connects_to = { database: { writing: :queue } }

  # Enable locale fallbacks for I18n (makes lookups for any locale fall back to
  # the I18n.default_locale when a translation cannot be found).
  config.i18n.fallbacks = true

  # Do not dump schema after migrations.
  config.active_record.dump_schema_after_migration = false

  # Only use :id for inspections in production.
  config.active_record.attributes_for_inspect = [ :id ]
end
