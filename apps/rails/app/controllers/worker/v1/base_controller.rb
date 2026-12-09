module Worker
  module V1
    # Every worker request is authenticated by the machine login of
    # `dirigent login`. A request about a project acts only while the login's
    # user administers the organization that owns it.
    class BaseController < ActionController::API
      include MachineLoginEndpoint

      class NotAdministrator < StandardError; end

      after_action :log_worker_request

      rescue_from NotAdministrator do |error|
        render_worker_error(:forbidden, "forbidden", error.message)
      end

      rescue_from WorkerTasks::ObservationOnly do
        render_worker_error(:forbidden, "forbidden", "Project is observation only; tasks cannot be requested")
      end

      rescue_from WorkerContract::IncompatibleSession do
        render_worker_error(:forbidden, "forbidden", "Worker session is incompatible with current project policy; update or restart the worker")
      end

      rescue_from WorkerContract::InvalidRequest do |error|
        render_worker_error(:bad_request, "invalid_request", error.message)
      end

      rescue_from Github::Unavailable do
        render_worker_error(
          :service_unavailable,
          "temporarily_unavailable",
          "GitHub authorization is temporarily unavailable",
          retryable: true
        )
      end

      # GitHub refused the request itself. The worker must not treat that as an
      # outage, and its operator needs GitHub's status and reason to act on.
      rescue_from Github::Rejected do |error|
        render_worker_error(:unprocessable_entity, "github_rejected", error.summary)
      end

      private

      def machine_login
        @machine_login ||= authenticate_machine_login!
      end

      # The project, once the signed-in user is known to administer its
      # organization. The message names no organization, which a non-member
      # must not learn.
      def authorize_project!(project)
        unless Membership.administrator?(user: machine_login.user, organization: project.organization)
          raise NotAdministrator, "This account (#{machine_login.user.email_address.truncate(80)}) does not administer the workspace that owns " \
            "project #{project.id}; ask one of its administrators for access"
        end
        @worker_project_id = project.id
        project
      end

      # A session opened by a machine login of the signed-in user, for a project
      # that user still administers. Another user's session is not found.
      def worker_session!(session_id = params[:session_id])
        login = machine_login
        session = WorkerSession.includes(:project, :machine_login).find_by(public_id: session_id.to_s)
        raise ActiveRecord::RecordNotFound unless session && session.machine_login&.user_id == login.user_id

        authorize_project!(session.project)
        session
      end

      def render_worker_error(status, code, message, retryable: false, action_url: nil)
        render json: {
          error: {
            code: code,
            message: message,
            request_id: request.request_id,
            retryable: retryable,
            action_url: action_url
          }.compact
        }, status: status
      end

      def log_worker_request
        Rails.logger.info(
          event: "worker_protocol_request",
          request_id: request.request_id,
          project_id: @worker_project_id,
          session_id: params[:session_id],
          status: response.status
        )
      end
    end
  end
end
