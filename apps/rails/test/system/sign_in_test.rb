require "application_system_test_case"

class SignInTest < ApplicationSystemTestCase
  test "a rejected sign-in is announced without account disclosure and recovers on desktop and mobile" do
    _organization, user, = create_foundation_records

    [ [ 1280, 900 ], [ 390, 844 ] ].each do |width, height|
      Capybara.reset_sessions!
      Rails.cache.clear # Each viewport starts below the sign-in rate limit.
      page.current_window.resize_to(width, height)
      visit sign_in_path

      fill_in "Email", with: "nobody@example.test"
      fill_in "Password", with: "not the password"
      click_on "Sign in"
      unknown_account = find("[role='alert']", text: "Unable to sign in").text

      fill_in "Email", with: user.email_address
      fill_in "Password", with: "not the password"
      click_on "Sign in"

      assert_selector "[role='alert']", exact_text: unknown_account
      assert_field "Email", with: user.email_address
      assert_field "Password", with: ""

      fill_in "Password", with: "correct horse battery staple"
      click_on "Sign in"

      assert_current_path dashboard_path
      assert_selector "h1", text: "Workspace overview"
      assert_equal page.evaluate_script("document.documentElement.clientWidth"),
        page.evaluate_script("document.documentElement.scrollWidth"), "no horizontal overflow at #{width}px"
    end
  end
end
