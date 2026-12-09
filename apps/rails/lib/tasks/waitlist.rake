# Operator-only waitlist tasks. They run with shell and database access; no web
# endpoint exports or deletes signups.
namespace :waitlist do
  desc "Export waitlist signups as CSV to WAITLIST_EXPORT_PATH (new file, mode 0600) or standard output"
  task export: :environment do
    path = ENV["WAITLIST_EXPORT_PATH"].presence
    if path
      File.open(path, File::WRONLY | File::CREAT | File::EXCL, 0o600) { |file| WaitlistSignup.export_csv(file) }
      warn "Exported #{WaitlistSignup.count} waitlist signups to #{path}"
    else
      WaitlistSignup.export_csv($stdout)
    end
  rescue Errno::EEXIST
    abort "#{path} already exists; choose a new WAITLIST_EXPORT_PATH"
  end

  desc "Delete the waitlist signup for EMAIL"
  task delete: :environment do
    email = ENV["EMAIL"]
    abort "Set EMAIL to the address to remove" if email.blank?

    normalized = WaitlistSignup.normalize_value_for(:email_address, email)
    if WaitlistSignup.remove(email)
      puts "Deleted the waitlist signup for #{normalized}."
    else
      puts "No waitlist signup exists for #{normalized}; nothing was deleted."
    end
  end
end
