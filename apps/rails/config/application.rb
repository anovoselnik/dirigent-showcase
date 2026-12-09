require_relative "boot"

require "rails"
# Pick the frameworks you want:
require "active_model/railtie"
require "active_job/railtie"
require "active_record/railtie"
# require "active_storage/engine"
require "action_controller/railtie"
# require "action_mailer/railtie"
# require "action_mailbox/engine"
# require "action_text/engine"
require "action_view/railtie"
require "action_cable/engine"
require "rails/test_unit/railtie"
require_relative "../lib/github_webhook_authentication"

# Require the gems listed in Gemfile, including any gems
# you've limited to :test, :development, or :production.
Bundler.require(*Rails.groups)

module Dirigent
  class Application < Rails::Application
    # Initialize configuration defaults for originally generated Rails version.
    config.load_defaults 8.1

    # Please, add to the `ignore` list any other `lib` subdirectories that do
    # not contain `.rb` files, or that should not be reloaded or eager loaded.
    # Common ones are `templates`, `generators`, or `middleware`, for example.
    config.autoload_lib(ignore: %w[assets tasks])
    config.active_record.schema_format = :sql
    config.active_job.enqueue_after_transaction_commit = :always
    config.solid_queue.connects_to = { database: { writing: :queue } }
    config.middleware.insert_before 0, GithubWebhookAuthentication

    notification_attempt_limit = Integer(ENV.fetch("NOTIFICATION_ATTEMPT_LIMIT", "3"), 10)
    unless (1..10).cover?(notification_attempt_limit)
      raise ArgumentError, "NOTIFICATION_ATTEMPT_LIMIT must be between 1 and 10"
    end
    config.x.notification_attempt_limit = notification_attempt_limit

    encryption_defaults = {
      primary_key: "dirigent-local-primary-key-32-bytes-minimum",
      deterministic_key: "dirigent-local-deterministic-key-32-bytes",
      key_derivation_salt: "dirigent-local-key-derivation-salt"
    }
    production_runtime = Rails.env.production? && ENV["SECRET_KEY_BASE_DUMMY"].blank?
    current_primary_key = ENV.fetch("ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY") do
      raise KeyError, "ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY is required" if production_runtime

      encryption_defaults.fetch(:primary_key)
    end
    previous_primary_keys = ENV.fetch("ACTIVE_RECORD_ENCRYPTION_PREVIOUS_PRIMARY_KEYS", "")
      .split(",").map(&:strip).reject(&:blank?)
    config.active_record.encryption.primary_key = [ *previous_primary_keys, current_primary_key ]
    config.active_record.encryption.store_key_references = true
    config.active_record.encryption.deterministic_key = ENV.fetch("ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY") do
      raise KeyError, "ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY is required" if production_runtime

      encryption_defaults.fetch(:deterministic_key)
    end
    config.active_record.encryption.key_derivation_salt = ENV.fetch("ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT") do
      raise KeyError, "ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT is required" if production_runtime

      encryption_defaults.fetch(:key_derivation_salt)
    end

    # Configuration for the application, engines, and railties goes here.
    #
    # These settings can be overridden in specific environments using the files
    # in config/environments, which are processed later.
    #
    # config.time_zone = "Central Time (US & Canada)"
    # config.eager_load_paths << Rails.root.join("extras")
  end
end
