ENV["RAILS_ENV"] ||= "test"
require_relative "../config/environment"
require "rails/test_help"

module ActiveSupport
  class TestCase
    parallelize(workers: 1)

    # Setup all fixtures in test/fixtures/*.yml for all tests in alphabetical order.
    fixtures :all

    setup { Rails.cache.clear }
    teardown { Rails.cache.clear }

    # Add more helper methods to be used by all tests here...
  end
end

module FoundationRecords
  def create_execution_session!(**attributes)
    session = WorkerSession.create!(**attributes, engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "test worker")
    session.project.update_columns(execution_session_id: session.id)
    session
  end

  IssuedMachineLogin = Data.define(:login, :plaintext)

  # A machine login for user, as `dirigent login` would store it.
  def issue_machine_login(user, name: "test machine")
    login, plaintext = MachineLogin.issue!(user: user, name: name)
    IssuedMachineLogin.new(login: login, plaintext: plaintext)
  end

  def create_foundation_records(email: "operator@example.com", slug: "acme")
    organization = Organization.create!(name: slug.capitalize, slug: slug)
    user = User.create!(email_address: email, password: "correct horse battery staple")
    Membership.create!(organization: organization, user: user, role: "admin")
    organization_status = OrganizationStatus.create!(organization: organization, state: "idle", detail: "No work scheduled")

    [ organization, user, organization_status ]
  end
end

ActiveSupport::TestCase.include FoundationRecords
