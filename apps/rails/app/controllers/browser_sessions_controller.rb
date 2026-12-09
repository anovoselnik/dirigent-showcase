class BrowserSessionsController < ApplicationController
  def index
    @browser_sessions = manageable_browser_sessions.includes(:user).order(last_used_at: :desc)
    @machine_logins = current_user.machine_logins.active.order(created_at: :desc)
  end

  def destroy
    browser_session = manageable_browser_sessions.find(params[:id])
    browser_session.revoke!

    if browser_session == current_browser_session
      cookies.delete(BrowserSession::COOKIE_NAME)
      reset_session
      redirect_to sign_in_path, notice: "Session revoked."
    else
      redirect_to browser_sessions_path, notice: "Session revoked."
    end
  end

  private

  def manageable_browser_sessions
    sessions = current_organization.browser_sessions.active
    current_membership.admin? ? sessions : sessions.where(user: current_user)
  end
end
