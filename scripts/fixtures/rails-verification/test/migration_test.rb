require "test_helper"

class MigrationTest < ActiveSupport::TestCase
  test "runs against the migration newer than schema.rb" do
    columns = ActiveRecord::Base.connection.columns(:companies).index_by(&:name)

    assert_not columns.fetch("sales_module_enabled").null
    assert ActiveRecord::Base.connection_pool.migration_context.get_all_versions.include?(20260911120000)
  end
end
