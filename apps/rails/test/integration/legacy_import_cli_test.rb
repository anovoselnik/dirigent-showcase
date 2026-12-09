require "test_helper"
require "open3"

class LegacyImportCliTest < ActiveSupport::TestCase
  test "offline command boots independently and rejects an unclassified source" do
    output, status = Open3.capture2e(
      {
        "RAILS_ENV" => "test",
        "LEGACY_DATABASE_URL" => ENV.fetch("DATABASE_URL", "postgresql:///dirigent_test"),
        "LEGACY_IMPORT_REPORT" => nil
      },
      Rails.root.join("bin/legacy-import").to_s,
      chdir: Rails.root
    )

    assert_not status.success?
    assert_includes output, "legacy source tables do not match the approved classification"
  end
end
