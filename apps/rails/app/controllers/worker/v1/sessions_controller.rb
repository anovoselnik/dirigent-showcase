module Worker
  module V1
    class SessionsController < BaseController
      def create
        machine_login # A refused login is told to sign in, before any project lookup.
        project = Project.find_by(id: params.require(:project_id))
        return render_worker_error(:not_found, "not_found", "Project #{params[:project_id].to_i} does not exist") unless project

        render json: WorkerContract::V1::Session.open!(
          machine_login: machine_login,
          project: authorize_project!(project),
          attributes: session_attributes
        ), status: :created
      rescue WorkerContract::V1::Session::OwnershipConflict => error
        render_worker_error(:conflict, "ownership_conflict", error.message)
      end

      def release
        session = worker_session!
        unless params[:execution_stopped] == true
          return render_worker_error(:conflict, "ownership_conflict", "Stop all owned execution before releasing ownership")
        end
        ExecutionHandoff.release!(session: session, settle: false)

        head :no_content
      rescue ExecutionHandoff::Blocked => error
        render_worker_error(:conflict, "ownership_conflict", error.message)
      rescue ActiveRecord::RecordNotFound
        render_worker_error(:not_found, "not_found", "Execution run was not registered")
      end

      private

      def session_attributes
        {
          execution: params[:execution]&.permit(:engine_id, :run_id, :owner)&.to_h&.symbolize_keys,
          protocol_version: params.require(:protocol_version),
          client_name: params.require(:client_name),
          client_version: params.require(:client_version)
        }
      end
    end
  end
end
