module Worker
  module V1
    class GithubReadAuthorizationsController < BaseController
      def create
        session = worker_session!
        project = session.project
        authorization = project.with_lock do
          session.reload.require_current_execution! if session.run_id.present?
          Github::ReadAuthorization.call(project: project)
        end
        response.headers["Cache-Control"] = "no-store"
        render json: authorization
      rescue ActiveRecord::RecordNotFound
        render_worker_error(:forbidden, "forbidden", "Worker session is not available for this project")
      rescue Github::PermissionDenied, Github::AuthenticationRequired, Github::RepositoryUnavailable
        render_worker_error(:forbidden, "github_app_required", "GitHub App read access is not available for this project",
          action_url: Projects::Connect.installation_url)
      rescue Github::RateLimited
        render_worker_error(:service_unavailable, "temporarily_unavailable", "GitHub authorization is temporarily unavailable", retryable: true)
      end
    end
  end
end
