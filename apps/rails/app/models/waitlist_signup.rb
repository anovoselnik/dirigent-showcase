class WaitlistSignup < ApplicationRecord
  # Campaign attribution is limited to these fields and short lowercase tokens,
  # so it cannot carry email addresses, URLs, referrers or arbitrary queries.
  ATTRIBUTION_FIELDS = %w[utm_source utm_medium utm_campaign].freeze
  ATTRIBUTION_TOKEN = /\A[a-z0-9][a-z0-9._-]{0,63}\z/
  EXPORT_COLUMNS = [ "email_address", "signed_up_at", *ATTRIBUTION_FIELDS ].freeze
  # Leading characters spreadsheets may evaluate as a formula or command.
  FORMULA_PREFIX = /\A[=+\-@\t\r|]/

  normalizes :email_address, with: ->(email) { email.strip.downcase }

  validates :email_address, presence: true, length: { maximum: 254 },
    format: { with: /\A[a-z0-9.!\#$%&'*+\/=\?^_`{|}~-]+@[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+\z/i }
  validates(*ATTRIBUTION_FIELDS, format: { with: ATTRIBUTION_TOKEN }, allow_nil: true)

  # Returns only allowlisted fields whose values are valid tokens; anything
  # else is dropped rather than stored or rejected.
  def self.attribution_from(params)
    ATTRIBUTION_FIELDS.each_with_object({}) do |field, attribution|
      value = params[field]
      next unless value.is_a?(String) && value.bytesize <= 256

      token = value.strip.downcase
      attribution[field] = token if token.match?(ATTRIBUTION_TOKEN)
    end
  end

  # Writes RFC 4180 CSV. Every cell is quoted, and cells a spreadsheet could
  # evaluate are prefixed with an apostrophe so they are read as text.
  def self.export_csv(io)
    io << csv_row(EXPORT_COLUMNS)
    find_each do |signup|
      io << csv_row([ signup.email_address, signup.created_at.utc.iso8601, *signup.attributes.values_at(*ATTRIBUTION_FIELDS) ])
    end
    io
  end

  def self.csv_row(values)
    values.map do |value|
      cell = value.to_s
      cell = "'#{cell}" if cell.match?(FORMULA_PREFIX)
      %("#{cell.gsub('"', '""')}")
    end.join(",") << "\r\n"
  end
  private_class_method :csv_row

  # Deletes the normalized address. Returns false when no signup matched.
  def self.remove(email)
    return false unless email.is_a?(String)

    where(email_address: normalize_value_for(:email_address, email)).delete_all.positive?
  end

  # Stores a validated address, or accepts that it is already stored, without
  # raising a uniqueness violation. PostgreSQL logs such violations with the
  # conflicting key, so duplicates must never reach the unique index as errors.
  # The address is sent as a bind (not inlined as `insert_all` does) so SQL
  # logging applies attribute filtering. A repeated signup keeps its original
  # attribution. Returns the committed record.
  def self.register!(email_address, attribution = {})
    email_address = normalize_value_for(:email_address, email_address)
    attribution = attribution.slice(*ATTRIBUTION_FIELDS)
    now = Time.current
    columns = [ "email_address", "created_at", *attribution.keys ]
    binds = [
      ActiveRecord::Relation::QueryAttribute.new("email_address", email_address, type_for_attribute(:email_address)),
      ActiveRecord::Relation::QueryAttribute.new("created_at", now, type_for_attribute(:created_at)),
      *attribution.map { |field, value| ActiveRecord::Relation::QueryAttribute.new(field, value, type_for_attribute(field)) }
    ]
    values = [ "$1", "$2", *(3..columns.size).map { |index| "$#{index}" } ]
    # A savepoint keeps a caller's transaction usable if storage rejects the row.
    with_connection do |connection|
      connection.transaction(requires_new: true) do
        connection.exec_query(<<~SQL.squish, "#{name} Register", binds)
          INSERT INTO #{quoted_table_name} (#{columns.join(", ")}, updated_at)
          VALUES (#{values.join(", ")}, $2)
          ON CONFLICT (email_address) DO NOTHING
        SQL
      end
    end
    find_by!(email_address: email_address)
  end
end
