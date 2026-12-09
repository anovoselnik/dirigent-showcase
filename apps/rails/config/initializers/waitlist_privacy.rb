# The privacy page names an operator contact for access and deletion requests.
# The production server boots without it but logs
# waitlist_privacy_contact_missing, and the page itself states that no contact
# is configured. Production logs go to standard output, so runners and tasks
# stay silent: operator scripts capture their output.
contact = ENV["WAITLIST_PRIVACY_CONTACT_EMAIL"].to_s.strip
contact = nil unless contact.match?(URI::MailTo::EMAIL_REGEXP)
Rails.application.config.x.waitlist_privacy_contact = contact

if contact.nil? && Rails.env.production? && defined?(Rails::Server)
  Rails.application.config.after_initialize do
    Rails.logger.warn(event: "waitlist_privacy_contact_missing", status: "missing")
  end
end
