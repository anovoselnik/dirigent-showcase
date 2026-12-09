require "application_system_test_case"

class DiscordNotificationTargetTest < ApplicationSystemTestCase
  class DirectoryDiscordClient
    def guilds(access_token:, after:, limit:)
      Discord::GuildPage.new(
        guilds: [ Discord::Guild.new(id: "guild-a", name: "Engineering") ],
        next_after: nil
      )
    end

    def channels(guild_id:)
      [ Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1) ]
    end
  end

  test "an administrator chooses a project Discord server and channel" do
    organization, user, = create_foundation_records
    project = create_project(organization: organization, user: user)
    DiscordConnection.connect!(
      organization: organization,
      actor: user,
      account: Discord::User.new(id: "4242", username: "octocat"),
      token: Discord::Token.new(
        access_token: "discord-access-token",
        refresh_token: "discord-refresh-token",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    )
    Discord.client = DirectoryDiscordClient.new
    sign_in(user: user, organization: organization)

    visit edit_project_discord_notification_target_path(project)
    select "Engineering", from: "Discord server"
    click_on "Load channels"
    select "Deployments", from: "Channel"
    click_on "Save Discord target"

    assert_current_path project_path(project, tab: "notifications")
    assert_text "Discord notification target saved."
    assert_text "Server: Engineering"
    assert_text "Channel: Deployments"
  ensure
    Discord.reset_client!
  end

  private

  def sign_in(user:, organization:)
    visit sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in"
    assert_current_path dashboard_path
  end

  def create_project(organization:, user:)
    project = Project.create!(organization: organization, created_by: user, name: "First")
    RepositoryBinding.create!(
      organization: organization,
      project: project,
      provider_repository_id: "101",
      owner: "acme",
      name: "first",
      full_name: "acme/first",
      default_branch: "main",
      private: true,
      archived: false,
      disabled: false,
      html_url: "https://github.com/acme/first"
    )
    project
  end
end
