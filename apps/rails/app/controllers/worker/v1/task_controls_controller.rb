module Worker
  module V1
    class TaskControlsController < BaseController
      rescue_from WorkerTasks::Conflict do |error|
        render_worker_error(:conflict, "task_report_conflict", error.message)
      end
      rescue_from Github::PermissionDenied, Github::AuthenticationRequired, Github::RepositoryUnavailable do
        render_worker_error(:forbidden, "forbidden", "GitHub App access is unavailable for this repository")
      end

      def show
        with_owner { |session| render json: WorkerTasks.control(session.project, after: params.fetch(:after, 0).to_i) }
      end

      def create
        with_owner do |session|
          task = if request.request_parameters["action"] == "abandon"
            WorkerTasks.abandon(session: session, resource_kind: params.require(:resource_kind), number: params.require(:number), attempt_id: params.require(:attempt_id))
          else
            WorkerTasks.request(session: session, resource_kind: params.require(:resource_kind), number: params.require(:number), request_id: params.require(:request_id))
          end
          render json: WorkerTasks.serialize(task)
        end
      end

      def report
        with_owner do |session|
          render json: WorkerTasks.report(session: session, report: request.request_parameters)
        rescue WorkerTasks::AttemptLimitReached => error
          # Rescued inside the owner lock so the blocked task summary commits.
          render_worker_error(:conflict, "task_report_conflict", error.message)
        end
      end

      def events
        with_owner do |session|
          WorkerTasks.consume_events(session: session, events: request.request_parameters.fetch("events"))
          head :no_content
        end
      end

      def authorization
        session = worker_session!
        authorization = Github::ControllerAuthorization.call(session: session)
        response.headers["Cache-Control"] = "no-store"
        render json: { token: authorization.access_token, expires_at: authorization.expires_at.iso8601(6),
          repository: session.project.repository_binding.normalized_full_name }
      rescue ActiveRecord::RecordNotFound
        render_worker_error(:forbidden, "forbidden", "Worker session is not available for this project")
      end

      private

      def with_owner
        session = worker_session!
        session.project.with_lock do
          session.reload.require_current_execution!
          yield session
        end
      rescue ActiveRecord::RecordNotFound
        render_worker_error(:forbidden, "forbidden", "Current execution run is required")
      end
    end
  end
end
