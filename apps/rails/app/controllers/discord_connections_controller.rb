class DiscordConnectionsController < ApplicationController
  before_action :require_organization_admin

  def show
    @discord_connection = current_organization.discord_connection
    @bot_invite_url = Discord.client.bot_invite_url
  end

  def oauth_start
    unless Discord.client.configured?
      redirect_to discord_connection_path, alert: "Discord OAuth is not configured."
      return
    end

    attempt, state = DiscordOauthAttempt.start!(
      organization: current_organization,
      browser_session: current_browser_session,
      initiated_by: current_user,
      return_to: params[:return_to]
    )
    redirect_to Discord.client.authorization_url(
      redirect_uri: oauth_redirect_uri,
      state: state,
      scopes: %w[identify guilds]
    ), allow_other_host: true
  end

  def oauth_callback
    attempt = DiscordOauthAttempt.consume!(
      state: params[:state],
      organization: current_organization,
      browser_session: current_browser_session,
      initiated_by: current_user
    )
    token = Discord.client.exchange_code(
      code: params.require(:code),
      redirect_uri: oauth_redirect_uri
    )
    account = Discord.client.user(access_token: token.access_token)
    DiscordConnection.connect!(
      organization: current_organization,
      actor: current_user,
      account: account,
      token: token
    )

    redirect_to attempt.return_to, notice: "Discord connected as #{account.username}."
  rescue DiscordOauthAttempt::InvalidState
    redirect_to discord_connection_path, alert: "This Discord connection request is invalid or has expired. Start again."
  rescue ActionController::ParameterMissing, Discord::Error
    redirect_to discord_connection_path, alert: "Discord could not be connected. Start again."
  end

  def destroy
    connection = current_organization.discord_connection
    result = connection && Discord::Disconnect.call(actor: current_user, connection: connection)
    if result&.error_code
      redirect_to discord_connection_path,
        alert: "Discord was disconnected locally, but Discord could not confirm remote revocation. Review authorized apps in Discord settings."
    else
      redirect_to discord_connection_path, notice: "Discord disconnected."
    end
  end

  private

  def oauth_redirect_uri
    ENV.fetch("DISCORD_OAUTH_REDIRECT_URI", discord_connection_oauth_callback_url)
  end
end
