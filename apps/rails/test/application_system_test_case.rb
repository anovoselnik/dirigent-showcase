require "test_helper"
require_relative "support/capybara_chrome_storage_reset"

class ApplicationSystemTestCase < ActionDispatch::SystemTestCase
  # Browser tests spend most of their time waiting on Chrome and the worker, so
  # they run in separate processes, each with its own Capybara server and
  # databases. PARALLEL_WORKERS overrides the count; small runs stay serial.
  parallelize(workers: 3, threshold: 10)

  # Verification often shares a loaded machine, so retrying matchers get more
  # than Capybara's two-second default before a slow render counts as a failure.
  Capybara.default_max_wait_time = 10

  setup do
    Rails.cache.clear
    page.current_window.resize_to(1280, 900)
  end

  driven_by :selenium, using: :headless_chrome, screen_size: [ 1280, 900 ], options: {
    browser: :chrome,
    timeout: 60
  } do |browser_options|
    browser_options.add_argument("--host-resolver-rules=MAP provider.test 127.0.0.1")
  end
end
