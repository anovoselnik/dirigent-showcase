class CreateWaitlistSignups < ActiveRecord::Migration[8.1]
  def change
    create_table :waitlist_signups do |t|
      t.string :email_address, null: false, limit: 254
      t.timestamps
    end

    add_index :waitlist_signups, :email_address, unique: true
    add_check_constraint :waitlist_signups,
      "email_address = lower(btrim(email_address)) AND char_length(email_address) > 0",
      name: "waitlist_signups_normalized_email"
  end
end
