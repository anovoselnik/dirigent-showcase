module Projects
  class Create
    class AlreadyExists < StandardError; end

    def self.call(actor:, organization:, provider_repository_id:, client: Github.client, repository: nil, development_mode: "automatic")
      raise ActiveRecord::RecordNotFound unless Membership.administrator?(user: actor, organization: organization)

      # A repository connection may supply metadata it has already resolved through this
      # organization's GitHub connection, before taking database locks.
      unless repository
        connection = organization.github_connection
        access_token = Github::ConnectionAccess.call(connection: connection, client: client)
        repository = client.repository(access_token: access_token, id: provider_repository_id.to_s)
      end
      raise Github::RepositoryUnavailable, "github_repository_unavailable" unless repository.id.to_s == provider_repository_id.to_s
      normalized_full_name = repository.full_name.downcase

      Project.transaction do
        project = Project.create!(organization: organization, created_by: actor, name: repository.name, development_mode: development_mode)
        project.create_repository_binding!(
          organization: organization,
          provider: "github",
          provider_repository_id: repository.id.to_s,
          provider_node_id: repository.node_id,
          owner: repository.owner,
          name: repository.name,
          full_name: repository.full_name,
          normalized_full_name: normalized_full_name,
          default_branch: repository.default_branch,
          private: repository.private,
          archived: repository.archived,
          disabled: repository.disabled,
          html_url: repository.html_url
        )
        project
      end
    rescue ActiveRecord::RecordNotUnique
      raise AlreadyExists
    end
  end
end
