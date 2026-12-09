require "test_helper"

class BrowserOriginTest < ActiveSupport::TestCase
  test "one bare https origin yields the allowed host and live-connection origin" do
    origin = BrowserOrigin.parse("https://Dirigent.Example.test/")
    assert_equal "dirigent.example.test", origin.host
    assert_equal "https://dirigent.example.test", origin.origin

    assert_equal "https://dirigent.example.test:8443", BrowserOrigin.parse("https://dirigent.example.test:8443").origin
    assert_equal "https://dirigent.example.test", BrowserOrigin.parse("https://dirigent.example.test:443").origin
  end

  test "insecure, path-bearing, credentialed and malformed origins are refused" do
    [
      "http://dirigent.example.test",
      "https://dirigent.example.test/app",
      "https://dirigent.example.test/?spa=1",
      "https://user:secret@dirigent.example.test",
      "dirigent.example.test",
      "https://",
      "https://exa mple.test",
      ""
    ].each do |value|
      assert_raises(ArgumentError, value) { BrowserOrigin.parse(value) }
    end
  end

  test "errors name the setting being parsed" do
    error = assert_raises(ArgumentError) { BrowserOrigin.parse("http://getdirigent.test", name: "MARKETING_ORIGIN") }
    assert_equal "MARKETING_ORIGIN must be a bare https:// origin", error.message
  end
end
