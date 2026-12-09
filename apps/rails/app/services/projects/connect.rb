module Projects
  # Connects a checkout to its project for `dirigent setup`: the project bound
  # to the repository among the organizations the user administers, or a new
  # one in the single organization whose GitHub connection can see it. Several
  # candidates are returned as choices; nothing is guessed.
  class Connect
    Result = Data.define(:project, :created, :choices)
    Choice = Data.define(:organization, :project)
    FALLBACK_INSTALLATION_URL = "https://github.com/settings/installations".freeze

    # A refusal the person running setup can act on; never an outage.
    class Refused < StandardError
      attr_reader :status, :code, :action_url

      def initialize(message, status:, code:, action_url: nil)
        super(message)
        @status = status
        @code = code
        @action_url = action_url
      end
    end

    def self.call(**options)
      new(**options).call
    end

    # Where the owner installs the GitHub App or accepts its permissions.
    def self.installation_url(client: Github.client)
      client.app_installation_url
    rescue Github::Error
      FALLBACK_INSTALLATION_URL
    end

    def initialize(user:, repository:, integrations_url:, project_id: nil, organization_slug: nil, client: Github.client)
      @user = user
      @repository = repository.to_s.downcase
      @integrations_url = integrations_url
      @project_id = project_id
      @organization_slug = organization_slug.presence
      @client = client
    end

    def call
      organizations = user.organizations.where(memberships: { role: "admin" }).order(:name, :id).to_a
      if organizations.empty?
        refuse(:forbidden, "forbidden", "This account administers no workspace; create one in the browser or ask to be made an administrator")
      end
      return chosen_project(organizations) if project_id

      organizations = [ chosen_organization(organizations) ] if organization_slug
      bound = bound_projects(organizations)
      return connected(bound.sole, created: false) if bound.one?
      return Result.new(project: nil, created: false, choices: bound.map { |project| Choice.new(project.organization, project) }) if bound.many?

      create_project(organizations)
    end

    private

    attr_reader :user, :repository, :integrations_url, :project_id, :organization_slug, :client

    def chosen_project(organizations)
      project = Project.includes(:organization, :repository_binding).find_by(id: project_id)
      refuse(:not_found, "not_found", "Project #{project_id} does not exist") unless project
      unless organizations.include?(project.organization)
        refuse(:forbidden, "forbidden", "This account does not administer the workspace that owns project #{project.id}; ask one of its administrators for access")
      end
      binding = project.repository_binding
      unless binding&.active? && binding.normalized_full_name == repository
        refuse(:conflict, "invalid_request", "Project #{project.id} is not bound to #{repository}; choose the project of this repository")
      end
      connected(project, created: false)
    end

    def chosen_organization(organizations)
      organizations.find { |organization| organization.slug == organization_slug } ||
        refuse(:not_found, "not_found", "This account administers no workspace named #{organization_slug.truncate(100)}")
    end

    def bound_projects(organizations)
      Project.joins(:repository_binding).includes(:organization, :repository_binding)
        .where(organization: organizations, repository_bindings: { normalized_full_name: repository, archived: false, disabled: false })
        .order(:organization_id, :id).to_a
    end

    # GitHub is asked first, outside any lock; the binding is checked again
    # under the organization lock, so a concurrent setup reuses its project.
    def create_project(organizations)
      visible = []
      unconnected = []
      organizations.each do |organization|
        remote = visible_repository(organization)
        if remote == :unconnected
          unconnected << organization
        elsif remote
          visible << [ organization, remote ]
        end
      end
      if visible.many?
        return Result.new(project: nil, created: false, choices: visible.map { |organization, _| Choice.new(organization, nil) })
      end
      if visible.empty?
        if unconnected.any?
          names = unconnected.map(&:name).to_sentence.truncate(120)
          refuse(:unprocessable_entity, "github_connection_required",
            "#{names} has no working GitHub connection, so #{repository} cannot be found; connect GitHub in the browser and rerun setup",
            action_url: integrations_url)
        end
        app_required(repository.split("/").first)
      end

      organization, remote = visible.sole
      refuse(:unprocessable_entity, "invalid_request", "#{remote.full_name} is archived or disabled on GitHub") if remote.archived || remote.disabled
      # A project created here is automatic, so it publishes.
      verify_app!(owner: remote.owner, repository_id: remote.id, publishes: true)
      created = false
      project = organization.with_lock do
        existing = organization.repository_bindings.find_by(normalized_full_name: repository)&.project
        existing || Projects::Create.call(actor: user, organization: organization, provider_repository_id: remote.id,
          repository: remote, client: client).tap { created = true }
      end
      refuse(:conflict, "invalid_request", "#{repository} is bound to project #{project.id}, whose repository is archived or disabled") unless project.repository_binding.active?
      Result.new(project: project, created: created, choices: [])
    rescue Projects::Create::AlreadyExists
      # Only one project may write to a repository. A concurrent setup may have
      # just created it in another workspace this account administers.
      bound = bound_projects(user.organizations.where(memberships: { role: "admin" }).to_a)
      return connected(bound.sole, created: false) if bound.one?

      refuse(:forbidden, "forbidden", "#{repository} is already connected to a project in a workspace this account does not administer")
    end

    def visible_repository(organization)
      token = Github::ConnectionAccess.call(connection: organization.github_connection, client: client)
      remote = client.repository_by_name(access_token: token, full_name: repository)
      remote if remote.full_name.downcase == repository
    rescue Github::AuthenticationRequired
      :unconnected
    rescue Github::RepositoryUnavailable, Github::PermissionDenied
      nil
    end

    def connected(project, created:)
      binding = project.repository_binding
      verify_app!(owner: binding.owner, repository_id: binding.provider_repository_id, installation_id: binding.provider_installation_id,
        publishes: project.development_mode != "observation_only")
      Result.new(project: project, created: created, choices: [])
    end

    # The worker reads the repository with the GitHub App, and a project that
    # publishes asks the coordinator for a controller token with write access,
    # so setup stops here when the App is not installed for the owner or lacks
    # a permission, rather than failing later as if the coordinator were down.
    def verify_app!(owner:, repository_id:, publishes:, installation_id: nil)
      installation_id = installation_id.presence || client.repository_installation_id(repository: repository)
      probe_token(installation_id, repository_id, Github::ReadAuthorization::PERMISSIONS)
      return unless publishes

      begin
        probe_token(installation_id, repository_id, Github::ControllerAuthorization::PERMISSIONS)
      rescue Github::PermissionDenied, Github::RepositoryUnavailable, Github::Rejected
        write_access_required(owner)
      end
    rescue Github::PermissionDenied, Github::RepositoryUnavailable, Github::Rejected
      app_required(owner)
    end

    def probe_token(installation_id, repository_id, permissions)
      token = client.installation_token(installation_id: installation_id, repository_id: repository_id, permissions: permissions)
      begin
        client.revoke_installation_token(access_token: token.access_token)
      rescue Github::Error
        nil # The token expires within the hour on its own.
      end
    end

    def write_access_required(owner)
      url = self.class.installation_url(client: client)
      refuse(:unprocessable_entity, "github_app_required",
        "The Dirigent GitHub App installed for #{owner.to_s.truncate(100)} lacks write access to #{repository.truncate(100)}, " \
          "which this project needs to publish; grant the App write access to contents, issues, pull requests and actions, then rerun setup",
        action_url: url)
    end

    def app_required(owner)
      url = self.class.installation_url(client: client)
      refuse(:unprocessable_entity, "github_app_required",
        "The Dirigent GitHub App is not installed for #{owner.to_s.truncate(100)} with access to #{repository.truncate(100)}, " \
          "or a required permission is not accepted; install or update it, then rerun setup",
        action_url: url)
    end

    def refuse(status, code, message, action_url: nil)
      raise Refused.new(message, status: status, code: code, action_url: action_url)
    end
  end
end
