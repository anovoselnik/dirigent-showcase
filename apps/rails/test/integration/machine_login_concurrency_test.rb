require "test_helper"

class MachineLoginConcurrencyTest < ActiveSupport::TestCase
  self.use_transactional_tests = false

  test "only one racing device exchange receives a machine login" do
    _, user, = create_foundation_records(email: "login-race@example.com", slug: "login-race")
    login_request, = MachineLoginRequest.start!(name: "race")
    login_request.confirm!(actor: user)
    ready, start, outcomes = Queue.new, Queue.new, Queue.new
    workers = 2.times.map do
      Thread.new do
        ready << true
        start.pop
        outcome = MachineLoginRequest.find(login_request.id).exchange!
        outcomes << outcome.fetch(:status).to_sym
      rescue MachineLoginRequest::Unavailable
        outcomes << :rejected
      ensure
        ActiveRecord::Base.connection_handler.clear_active_connections!
      end
    end
    2.times { ready.pop(timeout: 2) }
    2.times { start << true }
    workers.each(&:value)
    assert_equal [ :complete, :rejected ], 2.times.map { outcomes.pop }.sort
    assert_equal 1, user.machine_logins.count
    assert login_request.reload.consumed_at
  ensure
    workers&.each { |worker| worker.join(5) }
    user&.machine_logins&.destroy_all
    login_request&.destroy!
    user&.memberships&.each { |membership| membership.organization.destroy! }
    user&.destroy!
  end
end
