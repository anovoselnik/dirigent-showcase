module Worker
  module V1
    # `dirigent setup` connects a checkout to its project with the machine
    # login; no browser is involved.
    class RepositoryConnectionsController < BaseController
      rate_limit to: 30, within: 1.minute, with: -> { render_rate_limited }

      rescue_from Projects::Connect::Refused do |error|
        render_worker_error(error.status, error.code, error.message, action_url: error.action_url)
      end
      rescue_from Github::RateLimited do
        render_worker_error(:service_unavailable, "temporarily_unavailable", "GitHub is rate limiting the coordinator; retry setup shortly", retryable: true)
      end
      rescue_from Github::AuthenticationRequired do
        render_worker_error(:service_unavailable, "temporarily_unavailable", "The coordinator could not authenticate as its GitHub App; retry setup later", retryable: true)
      end

      def create
        result = Projects::Connect.call(
          user: machine_login.user,
          repository: params.require(:repository),
          project_id: params[:project_id],
          organization_slug: params[:organization],
          integrations_url: github_connection_url
        )
        render json: result.project ? connected(result) : choices(result)
      end

      private

      def connected(result)
        project = result.project
        @worker_project_id = project.id
        {
          protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
          status: "connected",
          project: {
            id: project.id,
            name: project.name,
            created: result.created,
            organization: organization_summary(project.organization),
            repository: project.repository_binding.normalized_full_name,
            development_mode: project.development_mode
          }
        }
      end

      def choices(result)
        {
          protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
          status: "choice_required",
          choices: result.choices.map do |choice|
            { organization: organization_summary(choice.organization), project_id: choice.project&.id, project_name: choice.project&.name }.compact
          end
        }
      end

      def organization_summary(organization)
        { id: organization.id, name: organization.name, slug: organization.slug }
      end
    end
  end
end
