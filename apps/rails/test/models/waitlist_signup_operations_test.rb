require "test_helper"

class WaitlistSignupOperationsTest < ActiveSupport::TestCase
  test "export writes normalized email, signup time and attribution as quoted CSV" do
    travel_to Time.utc(2026, 9, 24, 12, 30, 5) do
      WaitlistSignup.create!(email_address: " Operator@Example.TEST ", utm_source: "newsletter", utm_medium: "email", utm_campaign: "launch-2026")
    end
    WaitlistSignup.create!(email_address: "plain@example.test")

    rows = WaitlistSignup.export_csv(+"").split("\r\n")
    assert_equal '"email_address","signed_up_at","utm_source","utm_medium","utm_campaign"', rows.first
    assert_equal '"operator@example.test","2026-09-24T12:30:05Z","newsletter","email","launch-2026"', rows.second
    assert_match(/\A"plain@example\.test","[^"]+","","",""\z/, rows.third)
    assert_equal 3, rows.size
  end

  test "export neutralizes spreadsheet formulas and escapes quotes" do
    formulas = %w[=1+2@example.test +cmd@example.test -2+3@example.test |calc@example.test]
    formulas.each { |email| WaitlistSignup.create!(email_address: email) }
    csv = WaitlistSignup.export_csv(+"")
    formulas.each { |email| assert_includes csv, %("'#{email}",) }

    assert_equal %("'@SUM(A1)","say ""hi""","'\tTAB"\r\n), WaitlistSignup.send(:csv_row, [ "@SUM(A1)", 'say "hi"', "\tTAB" ])
  end

  test "remove deletes the normalized address and reports an absent one" do
    WaitlistSignup.create!(email_address: "remove-me@example.test")
    WaitlistSignup.create!(email_address: "keep@example.test")

    assert WaitlistSignup.remove("  Remove-Me@Example.TEST ")
    assert_not WaitlistSignup.remove("remove-me@example.test")
    assert_not WaitlistSignup.remove(nil)
    assert_equal [ "keep@example.test" ], WaitlistSignup.pluck(:email_address)
  end
end
