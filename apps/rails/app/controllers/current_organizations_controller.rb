class CurrentOrganizationsController < ApplicationController
  def update
    membership = current_user.memberships.includes(:organization).find_by!(organization_id: params[:organization_id])
    organization = membership.organization

    replace_browser_session!(user: current_user, organization: organization)

    redirect_to dashboard_path, notice: "Switched to #{organization.name}."
  end
end
