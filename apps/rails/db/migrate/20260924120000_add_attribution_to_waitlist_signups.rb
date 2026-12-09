# Signup attribution is limited to three allowlisted campaign fields with a
# short, lowercase token alphabet. It cannot hold an email address, a URL, a
# free-form query string or a referrer.
class AddAttributionToWaitlistSignups < ActiveRecord::Migration[8.1]
  FIELDS = %i[utm_source utm_medium utm_campaign].freeze

  def change
    FIELDS.each do |field|
      add_column :waitlist_signups, field, :string, limit: 64
      add_check_constraint :waitlist_signups, "#{field} ~ '^[a-z0-9][a-z0-9._-]{0,63}$'",
        name: "waitlist_signups_#{field}_token"
    end
  end
end
