class IntegrationsController < ApplicationController
  before_action :require_organization_admin

  def index
    @github_connection = current_organization.github_connection
    @discord_connection = current_organization.discord_connection
  end
end
