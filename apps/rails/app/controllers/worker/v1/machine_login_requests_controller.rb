module Worker
  module V1
    # The device side of `dirigent login`. The device token is its own bearer
    # proof; the browser confirmation is authenticated and CSRF protected
    # separately by MachineLoginConfirmationsController.
    class MachineLoginRequestsController < BaseController
      rate_limit to: 30, within: 1.minute, only: :create, with: -> { render_rate_limited }
      rate_limit to: 120, within: 1.minute, only: %i[exchange destroy], with: -> { render_rate_limited }
      rescue_from MachineLoginRequest::Unavailable do
        render_worker_error(:not_found, "not_found", "Login code expired, was cancelled or was already used; run `dirigent login` again")
      end

      def create
        login_request, token = MachineLoginRequest.start!(name: params.require(:name))
        render json: { device_token: token, code: login_request.code, expires_in: MachineLoginRequest::TTL.to_i,
          interval: MachineLoginRequest.poll_interval, verification_path: machine_login_confirmation_path }, status: :created
      rescue ActiveRecord::RecordInvalid
        render_worker_error(:bad_request, "invalid_request", "Machine name must be 1 to 100 printable characters")
      end

      def exchange
        render json: login_request.exchange!
      end

      def destroy
        login_request.cancel!
        head :no_content
      end

      private

      def login_request
        MachineLoginRequest.for_token!(bearer_token)
      end
    end
  end
end
