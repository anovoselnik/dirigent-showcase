class ApplicationController < ActionController::Base
  # Only allow modern browsers supporting webp images, web push, badges, import maps, CSS nesting, and CSS :has.
  allow_browser versions: :modern

  # Changes to the importmap will invalidate the etag for HTML responses
  stale_when_importmap_changes

  before_action :require_authentication
  rescue_from ActiveRecord::RecordNotFound, with: :render_not_found

  # Device confirmations a terminal sent the user to, resumed after sign-in.
  RETURN_AFTER_SIGN_IN = {
    "machine_login_confirmations" => :machine_login_confirmation_path
  }.freeze

  helper_method :current_user, :current_organization, :current_browser_session, :current_membership

  private

  def current_browser_session
    return @current_browser_session if defined?(@current_browser_session)

    @current_browser_session = BrowserSession.authenticate(cookies[BrowserSession::COOKIE_NAME])
  end

  def current_user
    current_browser_session&.user
  end

  def current_organization
    current_browser_session&.organization
  end

  def current_membership
    return @current_membership if defined?(@current_membership)

    @current_membership = Membership.find_by(user: current_user, organization: current_organization)
  end

  def require_authentication
    return if current_browser_session

    session[:return_after_sign_in] = controller_name if RETURN_AFTER_SIGN_IN.key?(controller_name)
    cookies.delete(BrowserSession::COOKIE_NAME)
    redirect_to sign_in_path
  end

  def require_organization_admin
    return if current_membership&.admin?

    render template: "errors/forbidden", status: :forbidden
  end

  def find_current_project
    current_organization.projects.find(params[:project_id])
  end

  def replace_browser_session!(user:, organization:)
    current_browser_session&.revoke!
    reset_session
    browser_session, token = BrowserSession.issue!(user: user, organization: organization)
    cookies[BrowserSession::COOKIE_NAME] = {
      value: token,
      expires: browser_session.expires_at,
      httponly: true,
      secure: Rails.env.production?,
      same_site: :lax
    }
  end

  def render_not_found
    render template: "errors/not_found", status: :not_found
  end
end
