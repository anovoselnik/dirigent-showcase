module WorkerContract
  module V1
    class Session
      # One coordinated revision: Rails and every worker change together.
      PROTOCOL_VERSION = "2026-12-04.1"
      class OwnershipConflict < StandardError; end

      # Opens a session for a project the machine login's user administers.
      # Execution ownership belongs to the user's run, so a fresh login of the
      # same user keeps a running engine's run.
      def self.open!(machine_login:, project:, attributes:)
        session = project.with_lock do
          identity = attributes[:execution]
          current = project.execution_session
          if identity && current
            unless current.engine_id == identity.fetch(:engine_id) && current.run_id == identity.fetch(:run_id) && current.machine_login&.user_id == machine_login.user_id
              raise OwnershipConflict, "Owned by #{current.owner.truncate(60)}; run #{current.run_id}. Stop that worker before starting another."
            end
            raise OwnershipConflict, current.transfer_error || "Ownership handoff is in progress; retry release before starting a new run" if current.transfer_started_at?
            next current
          end
          previous = WorkerSession.find_by(run_id: identity[:run_id]) if identity
          raise OwnershipConflict, "This execution run has already stopped; start a new run" if previous
          predecessor = project.worker_sessions.where.not(run_id: nil).order(:id).last if identity
          if predecessor && predecessor.engine_id != identity.fetch(:engine_id)
            ExecutionHandoff.verify!(session: predecessor)
          end
          created = WorkerSession.create!(
          public_id: identity ? identity.fetch(:run_id) : SecureRandom.uuid,
          organization: project.organization,
          project: project,
          machine_login: machine_login,
          protocol_version: PROTOCOL_VERSION,
          client_name: attributes.fetch(:client_name),
          client_version: attributes.fetch(:client_version),
          development_mode: project.development_mode,
          development_policy_version: project.development_policy_version,
          last_seen_at: Time.current,
          **(identity || {})
        )
          project.update_columns(execution_session_id: created.id) if identity
          created
        end
        repository_binding = project.repository_binding

        response = {
          session_id: session.public_id,
          project_id: session.project_id,
          protocol_version: session.protocol_version
        }
        response[:coordinator_status] = Heartbeat.coordinator_status(repository_binding) if repository_binding
        response[:development_mode] = session.development_mode
        response[:branch_update] = Effects::BranchUpdatePolicy.effective(project)
        response[:publication] = Effects::PublicationPolicy.effective(project)
        if repository_binding&.active?
          response[:repository] = {
            provider_id: repository_binding.provider_repository_id,
            full_name: repository_binding.full_name,
            normalized_full_name: repository_binding.normalized_full_name,
            default_branch: repository_binding.default_branch
          }
        end
        response
      rescue ExecutionHandoff::Blocked => error
        predecessor = project.worker_sessions.where.not(run_id: nil).order(:id).last
        predecessor&.update!(transfer_error: error.message)
        raise OwnershipConflict, error.message
      end
    end
  end
end
