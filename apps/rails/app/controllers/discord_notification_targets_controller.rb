class DiscordNotificationTargetsController < ApplicationController
  before_action :require_organization_admin
  before_action :load_project

  def edit
    load_directory
  rescue Discord::Error => error
    @directory_error = directory_error_message(error)
    @bot_invite_url = Discord.client.bot_invite_url if error.is_a?(Discord::BotNotInstalled)
    @guilds ||= []
    @channels ||= []
    render :edit, status: :unprocessable_content
  end

  def update
    connection = current_connection!
    guild_id = target_params.fetch(:guild_id)
    channel_id = target_params.fetch(:channel_id)
    guild = Discord.directory.guilds(connection: connection).find { |item| item.id == guild_id }
    raise Discord::PermissionDenied, "discord_guild_forbidden" unless guild

    channel = Discord.directory.channels(connection: connection, guild_id: guild_id)
      .find { |item| item.id == channel_id }
    raise Discord::PermissionDenied, "discord_channel_forbidden" unless channel

    DiscordNotificationTarget.configure!(
      project: @project,
      connection: connection,
      guild: guild,
      channel: channel
    )
    redirect_to project_path(@project, tab: "notifications"), notice: "Discord notification target saved."
  rescue KeyError, Discord::Error => error
    @selected_guild_id = params.dig(:discord_notification_target, :guild_id).to_s
    @selected_channel_id = params.dig(:discord_notification_target, :channel_id).to_s
    @directory_error = error.is_a?(KeyError) ? "Choose a Discord server and channel." : directory_error_message(error)
    begin
      load_directory
    rescue Discord::Error
      @guilds = []
      @channels = []
    end
    render :edit, status: :unprocessable_content
  end

  def test
    result = Notifications::DeliverTest.call(actor: current_user, project: @project)
    if result.error_code
      redirect_to project_path(@project, tab: "notifications"), alert: Discord.delivery_failure_message(result.error_code)
    else
      redirect_to project_path(@project, tab: "notifications"), notice: "Discord test notification delivered."
    end
  end

  private

  def load_project
    @project = current_organization.projects.find(params[:project_id])
  end

  def load_directory
    connection = current_connection!
    @target = @project.discord_notification_target
    @selected_guild_id ||= params[:guild_id].presence || @target&.guild_id
    @selected_channel_id ||= @target&.channel_id
    @guilds = Discord.directory.guilds(connection: connection)
    @channels = if @selected_guild_id.present?
      Discord.directory.channels(connection: connection, guild_id: @selected_guild_id)
    else
      []
    end
  end

  def current_connection!
    current_organization.discord_connection.tap do |connection|
      Discord::ConnectionAccess.call(connection: connection)
    end
  end

  def target_params
    params.expect(discord_notification_target: %i[guild_id channel_id])
  end

  def directory_error_message(error)
    case error
    when Discord::AuthenticationRequired then "Reconnect Discord to continue."
    when Discord::BotNotInstalled then "Install the Dirigent bot in that Discord server."
    when Discord::PermissionDenied then "Dirigent does not have permission to use that Discord server or channel."
    when Discord::RateLimited then "Discord is rate limiting directory requests. Try again later."
    else "Discord is temporarily unavailable. Try again later."
    end
  end
end
