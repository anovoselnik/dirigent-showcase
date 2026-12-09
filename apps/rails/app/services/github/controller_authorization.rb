module Github
  class ControllerAuthorization
    PERMISSIONS = { contents: "write", issues: "write", pull_requests: "write", actions: "write" }.freeze

    def self.call(session:, client: Github.client)
      project = session.project
      authority = project.with_lock do
        session.reload.require_current_execution!
        raise PermissionDenied, "publication_not_allowed" if project.development_mode == "observation_only"
        raise RepositoryUnavailable, "repository_unavailable" unless project.repository_binding&.active?
        session.controller_tokens.create!
      end
      binding = project.repository_binding
      begin
        installation_id = binding.provider_installation_id.presence || client.repository_installation_id(repository: binding.normalized_full_name)
        installation = client.installation_token(installation_id: installation_id,
          repository_id: binding.provider_repository_id, permissions: PERMISSIONS)
      rescue Error
        # A failed issuance hands no token to this run, whether GitHub refused
        # it or its response was lost, so no authority remains for handoff to
        # revoke. A token GitHub may still have minted is held by nobody.
        authority.destroy!
        raise
      end
      # Persist before responding, including when handoff froze this run during issuance.
      authority.update!(token: installation.access_token, expires_at: installation.expires_at)
      project.with_lock { session.reload.require_current_execution! }
      installation
    end
  end
end
