ActiveRecord::Schema[7.0].define(version: 2026_09_10_000000) do
  create_table "companies", force: :cascade do |t|
    t.string "name", null: false
  end
end
