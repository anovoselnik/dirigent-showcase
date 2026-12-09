require "test_helper"

class OrganizationStatusChannelTest < ActionCable::Channel::TestCase
  tests OrganizationStatusChannel

  setup do
    @organization, @user, @organization_status = create_foundation_records
    @browser_session, = BrowserSession.issue!(user: @user, organization: @organization)
    stub_connection browser_session_id: @browser_session.id
  end

  test "subscribes to the signed stream belonging to the current organization" do
    subscribe(
      signed_stream_name: signed_stream(@organization),
      organization_status_id: @organization_status.id
    )

    assert subscription.confirmed?
    assert_has_stream verified_stream(@organization)
  end

  test "rejects a valid stream signed for another organization" do
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_status = OrganizationStatus.create!(organization: other_organization, state: "idle", detail: "Private")

    subscribe(
      signed_stream_name: signed_stream(other_organization),
      organization_status_id: other_status.id
    )

    assert subscription.rejected?
  end

  test "rejects a tampered stream identity" do
    subscribe(
      signed_stream_name: "not-a-signed-stream",
      organization_status_id: @organization_status.id
    )

    assert subscription.rejected?
  end

  private

  def signed_stream(organization)
    Turbo::StreamsChannel.signed_stream_name([ organization, :status ])
  end

  def verified_stream(organization)
    Turbo::StreamsChannel.verified_stream_name(signed_stream(organization))
  end
end
