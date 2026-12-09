# Revokes one of the signed-in user's machine logins from browser settings.
class MachineLoginsController < ApplicationController
  def destroy
    current_user.machine_logins.active.find(params[:id]).revoke!
    redirect_to browser_sessions_path, notice: "Machine login revoked. That machine must run `dirigent login` again."
  end
end
