class DiscordConnection < ApplicationRecord
  include ProviderConnectionHealth

  belongs_to :organization
  belongs_to :connected_by, class_name: "User"
  belongs_to :revoked_by, class_name: "User", optional: true

  encrypts :access_token
  encrypts :refresh_token

  validates :account_id, :account_username, presence: true
  validates :account_id, :account_username, length: { maximum: 100 }
  validates :access_token, presence: true, if: :credentials_required?
  validates :organization_id, uniqueness: true
  validate :scopes_are_strings

  scope :usable, -> { where(revoked_at: nil, invalidated_at: nil) }

  def self.connect!(organization:, actor:, account:, token:)
    organization.with_lock do
      connection = find_or_initialize_by(organization: organization)
      connection.assign_attributes(
        connected_by: actor,
        account_id: account.id.to_s,
        account_username: account.username,
        access_token: token.access_token,
        refresh_token: token.refresh_token,
        scopes: token.scopes,
        access_token_expires_at: token.access_token_expires_at,
        refresh_token_expires_at: token.refresh_token_expires_at,
        revoked_by: nil,
        revoked_at: nil,
        revocation_attempted_at: nil,
        provider_revoked_at: nil,
        revocation_error_code: nil,
        invalidated_at: nil,
        last_error_code: nil
      )
      connection.save!
      connection
    end
  end

  def usable?
    revoked_at.nil? && invalidated_at.nil? && access_token.present?
  end

  private

  def credentials_required?
    revoked_at.nil? && invalidated_at.nil?
  end

  def scopes_are_strings
    return if scopes.is_a?(Array) && scopes.all? { |scope| scope.is_a?(String) }

    errors.add(:scopes, "must be a list of strings")
  end
end
