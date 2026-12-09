require "test_helper"

class WaitlistSignupConcurrencyTest < ActiveSupport::TestCase
  self.use_transactional_tests = false

  setup { WaitlistSignup.delete_all }
  teardown { WaitlistSignup.delete_all }

  test "concurrent duplicate registrations store one record without uniqueness errors" do
    failures = Queue.new
    database_errors = Queue.new
    ids = Queue.new
    subscriber = ActiveSupport::Notifications.subscribe("sql.active_record") do |event|
      database_errors << event.payload[:exception].first if event.payload[:exception]
    end
    start = Queue.new
    threads = 4.times.map do
      Thread.new do
        WaitlistSignup.with_connection do
          start.pop
          ids << WaitlistSignup.register!("Race@Example.com").id
        end
      rescue StandardError => error
        failures << error
      ensure
        ActiveRecord::Base.connection_handler.clear_active_connections!
      end
    end
    4.times { start << true }
    threads.each(&:join)
    ActiveSupport::Notifications.unsubscribe(subscriber)

    assert_empty failures
    assert_empty database_errors
    assert_equal 1, 4.times.map { ids.pop }.uniq.size
    assert_equal 1, WaitlistSignup.where(email_address: "race@example.com").count
  end
end
