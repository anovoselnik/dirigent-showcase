require "test_helper"

class MarketingHostTest < ActiveSupport::TestCase
  APP_ORIGIN = BrowserOrigin.parse("https://dirigent.example.test")

  test "one bare https origin yields the apex and www hosts" do
    marketing_host = MarketingHost.parse("https://GetDirigent.example/", app_origin: APP_ORIGIN)

    assert_equal "https://getdirigent.example", marketing_host.origin.origin
    assert_equal %w[getdirigent.example www.getdirigent.example], marketing_host.hosts
  end

  test "insecure, path-bearing and malformed origins are refused by name" do
    [ "http://getdirigent.example", "https://getdirigent.example/home", "getdirigent.example", "" ].each do |value|
      error = assert_raises(ArgumentError, value) { MarketingHost.parse(value, app_origin: APP_ORIGIN) }
      assert_equal "MARKETING_ORIGIN must be a bare https:// origin", error.message
    end
  end

  test "the marketing hosts cannot overlap the app origin" do
    { "https://dirigent.example.test" => "https://dirigent.example.test",
      "https://example.test" => "https://www.example.test" }.each do |value, app_origin|
      error = assert_raises(ArgumentError, value) do
        MarketingHost.parse(value, app_origin: BrowserOrigin.parse(app_origin))
      end
      assert_equal "MARKETING_ORIGIN must use a different host than APP_ORIGIN", error.message
    end
  end
end
