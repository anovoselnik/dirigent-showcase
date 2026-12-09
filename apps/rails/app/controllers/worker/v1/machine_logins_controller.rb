module Worker
  module V1
    # Requests authenticated by a machine login: who it signs in, and logout.
    class MachineLoginsController < BaseController
      rate_limit to: 120, within: 1.minute, with: -> { render_rate_limited }

      def show
        login = authenticate_machine_login!
        render json: {
          protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
          user: { email_address: login.user.email_address },
          organizations: login.administered_organizations.map { |organization|
            { id: organization.id, name: organization.name, slug: organization.slug }
          },
          machine_login: { name: login.name, created_at: login.created_at.iso8601 }
        }
      end

      def destroy
        authenticate_machine_login!.revoke!
        head :no_content
      end
    end
  end
end
