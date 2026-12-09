require "capybara/selenium/driver"
require "capybara/selenium/driver_specializations/chrome_driver"

# Capybara 3.40.0 clears storage between tests with
# Storage.clearDataForOrigin(origin: "*"). Chrome 158 rejects "*" as an
# invalid URL, so every system test errors in teardown. Clear cookies for the
# whole browser and the remaining storage for the app server's origin instead.
# Remove once Capybara ships a fix (teamcapybara/capybara#2865).
module CapybaraChromeStorageReset
  private

  def execute_cdp(cmd, params = {})
    return super unless cmd == "Storage.clearDataForOrigin" && params[:origin] == "*"

    super("Network.clearBrowserCookies")
    types = params[:storageTypes].to_s.split(",") - [ "cookies" ]
    server = Capybara.current_session.server
    return if types.empty? || server.nil?

    super(cmd, origin: "http://#{server.host}:#{server.port}", storageTypes: types.join(","))
  end
end

Capybara::Selenium::Driver::ChromeDriver.prepend(CapybaraChromeStorageReset)
