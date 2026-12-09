require "test_helper"

class EncryptedTokenRotationTest < ActiveSupport::TestCase
  setup do
    @organization, @user, = create_foundation_records(email: "rotation69@example.com", slug: "rotation69")
    @old_key_provider = key_provider("old-primary-key-for-token-rotation")
    @rotated_key_provider = key_provider(
      "old-primary-key-for-token-rotation",
      "new-primary-key-for-token-rotation"
    )
    @new_key_provider = key_provider("new-primary-key-for-token-rotation")
  end

  test "GitHub credentials remain readable and can be re-encrypted during key rotation" do
    connection = with_key_provider(@old_key_provider) do
      GithubConnection.create!(
        organization: @organization,
        connected_by: @user,
        account_id: "4242",
        account_login: "octocat",
        access_token: "github-access-secret",
        refresh_token: "github-refresh-secret",
        scopes: %w[read:user repo]
      )
    end

    assert_rotates_credentials(
      connection,
      access_token: "github-access-secret",
      refresh_token: "github-refresh-secret"
    )
  end

  test "Discord credentials remain readable and can be re-encrypted during key rotation" do
    connection = with_key_provider(@old_key_provider) do
      DiscordConnection.create!(
        organization: @organization,
        connected_by: @user,
        account_id: "4343",
        account_username: "octodiscord",
        access_token: "discord-access-secret",
        refresh_token: "discord-refresh-secret",
        scopes: %w[identify guilds]
      )
    end

    assert_rotates_credentials(
      connection,
      access_token: "discord-access-secret",
      refresh_token: "discord-refresh-secret"
    )
  end

  private

  def assert_rotates_credentials(connection, access_token:, refresh_token:)
    old_ciphertext = connection.ciphertext_for(:access_token)

    with_key_provider(@rotated_key_provider) do
      connection.reload
      assert_equal access_token, connection.access_token
      assert_equal refresh_token, connection.refresh_token
      connection.encrypt
    end

    connection.reload
    assert_not_equal old_ciphertext, connection.ciphertext_for(:access_token)
    with_key_provider(@new_key_provider) do
      connection.reload
      assert_equal access_token, connection.access_token
      assert_equal refresh_token, connection.refresh_token
    end
  end

  def key_provider(*keys)
    ActiveRecord::Encryption::DerivedSecretKeyProvider.new(keys)
  end

  def with_key_provider(key_provider, &)
    ActiveRecord::Encryption.with_encryption_context(key_provider: key_provider, &)
  end
end
