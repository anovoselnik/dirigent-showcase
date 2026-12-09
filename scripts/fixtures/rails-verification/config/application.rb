require "rails"
require "active_record/railtie"

module RailsVerificationFixture
  class Application < Rails::Application
    config.load_defaults 8.1
    config.eager_load = false
    config.logger = Logger.new(nil)
    config.secret_key_base = "fixture-secret-key-base"
  end
end
