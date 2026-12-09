# Handoff fences the run before contacting GitHub. A failed transfer retains
# ownership, and retries resume from durable token and external-write identities.
module ExecutionHandoff
  class Blocked < StandardError; end

  def self.release!(session:, client: Github.client, settle: true)
    project = session.project
    project.with_lock do
      session.reload
      return if session.released_at?
      raise Blocked, "This run no longer owns the project" unless project.execution_session_id == session.id
      session.update!(transfer_started_at: session.transfer_started_at || Time.current, transfer_error: nil)
    end
    session.controller_tokens.order(:id).each do |authority|
      next if authority.ended?
      if authority.token.blank?
        raise Blocked, "GitHub token issuance is still in progress; retry handoff shortly. No replacement may execute while the token is unknown."
      end
      client.revoke_installation_token(access_token: authority.token)
      authority.update!(revoked_at: Time.current, token: nil)
    end
    project.with_lock do
      session.reload
      return if session.released_at?
      raise Blocked, "This run no longer owns the project" unless project.execution_session_id == session.id
      unsettled = session.controller_tokens.reject(&:ended?)
      raise Blocked, "Controller token issuance is still in progress; retry handoff" if unsettled.any?
      verify!(session: session, client: client) if settle
      Tasks.interrupt_run!(project: project, run_id: session.run_id)
      session.update!(released_at: Time.current, lifecycle_tasks: [], transfer_error: nil)
      project.update_columns(execution_session_id: nil)
    end
  rescue Github::Error
    message = "GitHub could not revoke or verify the old run's writes. Restore GitHub App access and retry handoff."
    session.update!(transfer_error: message)
    raise Blocked, message
  rescue Blocked => error
    session.update!(transfer_error: error.message)
    raise
  end
  def self.verify!(session:, client: Github.client)
    return if session.transfer_verified_at?
    Github::HandoffObservation.call(project: session.project, client: client)
    session.update!(transfer_verified_at: Time.current, transfer_error: nil)
  rescue Github::Error
    raise Blocked, "GitHub could not verify the old run's writes. Restore GitHub App access and retry starting the replacement."
  end
end
