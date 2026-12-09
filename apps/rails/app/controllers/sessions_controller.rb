class SessionsController < ApplicationController
  skip_before_action :require_authentication, only: %i[new create]
  rate_limit to: 5, within: 1.minute, only: :create, with: :render_rate_limit

  def new
  end

  def create
    user = User.authenticate_for_session(
      email_address: params[:email_address].to_s.strip.downcase,
      password: params[:password].to_s
    )
    organization = organization_for(user) if user&.enabled?

    if authentic_membership?(user, organization)
      return_to = session.delete(:return_after_sign_in)
      replace_browser_session!(user: user, organization: organization)
      redirect_to return_path_after_sign_in(return_to)
    else
      flash.now[:alert] = "Unable to sign in. Check your email and password or contact your administrator."
      render :new, status: :unprocessable_content
    end
  end

  def destroy
    current_browser_session.revoke!
    cookies.delete(BrowserSession::COOKIE_NAME)
    reset_session
    redirect_to sign_in_path
  end

  private

  def return_path_after_sign_in(controller)
    send(RETURN_AFTER_SIGN_IN.fetch(controller, :dashboard_path))
  end

  def organization_for(user)
    # Retain support for explicit workspace hints from existing clients. Every
    # choice is membership-scoped, including the previously used workspace.
    organizations = user.organizations
    if params[:organization_slug].present?
      hinted_organization = organizations.find_by(slug: params[:organization_slug].to_s.strip.downcase)
      return hinted_organization if hinted_organization
    end

    previous = user.browser_sessions.where(organization_id: organizations.select(:id))
      .order(last_used_at: :desc).first
    organizations.find_by(id: previous&.organization_id) || organizations.order(:name, :id).first
  end

  def render_rate_limit
    flash.now[:alert] = "Too many sign-in attempts. Try again in a minute."
    render :new, status: :too_many_requests
  end

  def authentic_membership?(user, organization)
    membership_exists = Membership.exists?(user_id: user&.id, organization_id: organization&.id)
    user&.enabled? && membership_exists
  end
end
