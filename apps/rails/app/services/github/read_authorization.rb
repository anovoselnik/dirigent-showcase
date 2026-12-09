module Github
  class ReadAuthorization
    PERMISSIONS = { contents: "read", issues: "read", pull_requests: "read", checks: "read", actions: "read", administration: "read" }.freeze

    def self.call(project:, client: Github.client)
      binding = project.repository_binding
      unless binding&.active? && binding.provider == "github"
        raise PermissionDenied, "github_read_not_configured"
      end

      installation_id = binding.provider_installation_id.presence ||
        client.repository_installation_id(repository: binding.normalized_full_name)
      token = client.installation_token(
        installation_id: installation_id,
        repository_id: binding.provider_repository_id,
        permissions: PERMISSIONS
      )
      {
        project_id: project.id,
        repository: binding.normalized_full_name,
        repository_id: binding.provider_repository_id,
        token: token.access_token,
        expires_at: token.expires_at.iso8601,
        permissions: PERMISSIONS
      }
    end
  end
end
