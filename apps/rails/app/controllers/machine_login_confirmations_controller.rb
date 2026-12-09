# The browser side of `dirigent login`: the signed-in user confirms the code
# their terminal shows, and that machine receives a login for them. The code must
# be typed: a link carrying a code never reaches the confirmation step.
class MachineLoginConfirmationsController < ApplicationController
  before_action { response.headers["Cache-Control"] = "no-store" }
  rate_limit to: 20, within: 1.minute
  rescue_from MachineLoginRequest::Unavailable, with: :unavailable

  def show
  end

  def create
    @login_request = MachineLoginRequest.awaiting_confirmation!(params[:code])
    render :show
  end

  def update
    login_request = MachineLoginRequest.awaiting_confirmation!(params[:code])
    case params[:decision]
    when "confirm"
      login_request.confirm!(actor: current_user)
      outcome = "confirmed"
    when "cancel"
      login_request.cancel!
      outcome = "cancelled"
    else
      raise MachineLoginRequest::Unavailable
    end
    redirect_to machine_login_confirmation_path, status: :see_other, flash: { machine_login_status: outcome }
  end

  private

  def unavailable
    @login_request = nil
    flash.now[:alert] = "This login code is unavailable, expired or already used. Run `dirigent login` again."
    render :show, status: :unprocessable_content
  end
end
