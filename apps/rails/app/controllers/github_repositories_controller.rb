class GithubRepositoriesController < ApplicationController
  before_action :require_organization_admin

  def index
    connection = current_organization.github_connection
    access_token = Github::ConnectionAccess.call(connection: connection)
    @repository_page = Github.client.repositories(
      access_token: access_token,
      page: requested_page,
      per_page: 100
    )
  rescue Github::AuthenticationRequired
    redirect_to github_connection_path, alert: "Reconnect GitHub to browse repositories."
  rescue Github::PermissionDenied
    redirect_to github_connection_path, alert: "GitHub did not grant access to repository metadata. Reconnect with the required permissions."
  rescue Github::RateLimited
    redirect_to github_connection_path, alert: "GitHub's rate limit was reached. Try again later."
  rescue Github::Unavailable, Github::Rejected
    redirect_to github_connection_path, alert: "GitHub is temporarily unavailable. Try again later."
  end

  private

  def requested_page
    page = Integer(params.fetch(:page, 1), exception: false)
    page&.positive? ? page : 1
  end
end
