class GithubConnectionsController < ApplicationController
  before_action :require_organization_admin

  def show
    @github_connection = current_organization.github_connection
  end

  def oauth_start
    unless Github.client.configured?
      redirect_to github_connection_path, alert: "GitHub OAuth is not configured."
      return
    end

    attempt, state = GithubOauthAttempt.start!(
      organization: current_organization,
      browser_session: current_browser_session,
      initiated_by: current_user,
      return_to: params[:return_to]
    )

    redirect_to Github.client.authorization_url(
      redirect_uri: oauth_redirect_uri,
      state: state,
      code_challenge: attempt.code_challenge,
      scopes: ENV.fetch("GITHUB_OAUTH_SCOPES", "read:user repo").split
    ), allow_other_host: true
  end

  def oauth_callback
    attempt = GithubOauthAttempt.consume!(
      state: params[:state],
      organization: current_organization,
      browser_session: current_browser_session,
      initiated_by: current_user
    )
    token = Github.client.exchange_code(
      code: params.require(:code),
      code_verifier: attempt.code_verifier,
      redirect_uri: oauth_redirect_uri
    )
    account = Github.client.user(access_token: token.access_token)
    GithubConnection.connect!(
      organization: current_organization,
      actor: current_user,
      account: account,
      token: token
    )

    redirect_to attempt.return_to, notice: "GitHub connected as #{account.login}."
  rescue GithubOauthAttempt::InvalidState
    redirect_to github_connection_path, alert: "This GitHub connection request is invalid or has expired. Start again."
  rescue ActionController::ParameterMissing, Github::Error
    redirect_to github_connection_path, alert: "GitHub could not be connected. Start again."
  end

  def destroy
    connection = current_organization.github_connection
    result = connection && Github::Disconnect.call(
      actor: current_user,
      connection: connection
    )
    if result&.error_code
      redirect_to github_connection_path,
        alert: "GitHub was disconnected locally, but GitHub could not confirm remote revocation. Review the app in GitHub settings."
    else
      redirect_to github_connection_path, notice: "GitHub disconnected."
    end
  end

  private

  def oauth_redirect_uri
    ENV.fetch("GITHUB_OAUTH_REDIRECT_URI", github_connection_oauth_callback_url)
  end
end
