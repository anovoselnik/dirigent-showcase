class ProjectsController < ApplicationController
  before_action :require_organization_admin, only: %i[create edit update]
  before_action :set_project, only: %i[show edit update]

  def index
    @projects = current_organization.projects.includes(:repository_binding).order(created_at: :desc)
  end

  def show
    @tab = params[:tab].presence_in(%w[overview monitoring notifications authority dependencies]) || "overview"
    case @tab
    when "overview"
      @tasks = @project.tasks.includes(:resource_monitor, :task_attempts, publication: :repository_binding).order(updated_at: :desc).limit(20)
      @task_counts = Tasks::Status.counts(@project.tasks)
      @worker_sessions = @project.worker_sessions.where.not(run_id: nil).includes(:project).order(last_seen_at: :desc).limit(3)
    when "notifications"
      @discord_notification_target = @project.discord_notification_target
      @notification_intents = @project.notification_intents.order(created_at: :desc).limit(20)
    when "monitoring"
      @current_work_outcomes = RepositoryMonitoring::CurrentWork.new(@project.repository_binding).affected_resources if @project.repository_binding
    when "dependencies"
      @dependency_graph = Dependencies::Graph.new(@project)
      @dependency_monitors = @project.resource_monitors.where(id: @project.resource_dependencies.select(:prerequisite_id))
        .or(@project.resource_monitors.where(id: @project.resource_dependencies.select(:dependent_id))).includes(:task).order(:id)
    end
  end

  def edit
  end

  def update
    @project.assign_attributes(project_configuration_params.slice(:development_mode, :publication_readiness, :name, :lock_version, :excluded_authors_text, :excluded_labels_text, :effect_pull_requests_text, :branch_update_strategy, :branch_update_conflicts, :branch_update_max_attempts, :branch_update_timeout_seconds, :branch_update_owned_pull_requests_text, :shadow_evidence_sha256, :maintenance_authors_text, :maintenance_labels_text, :maintenance_branches_text, :dependency_links_text, :bot_logins_text))
    @project.configure_effects(
      enabled: project_configuration_params[:effects_enabled],
      allowed_kinds: project_configuration_params[:allowed_effect_kinds]
    ) if project_configuration_params.key?(:effects_enabled)
    @project.save!
    if turbo_frame_request?
      flash.now[:notice] = "Project configuration updated."
      render :edit
    else
      redirect_to project_path(@project), notice: "Project configuration updated."
    end
  rescue ActiveRecord::RecordInvalid
    render :edit, status: :unprocessable_content
  rescue ActiveRecord::RecordNotUnique
    @project.errors.add(:development_mode, "requires exclusive write ownership of this repository")
    render :edit, status: :unprocessable_content
  rescue ActiveRecord::StaleObjectError
    @project.reload
    @project.assign_attributes(project_configuration_params.slice(:development_mode, :publication_readiness, :name, :excluded_authors_text, :excluded_labels_text, :effect_pull_requests_text, :branch_update_strategy, :branch_update_conflicts, :branch_update_max_attempts, :branch_update_timeout_seconds, :branch_update_owned_pull_requests_text, :shadow_evidence_sha256, :maintenance_authors_text, :maintenance_labels_text, :maintenance_branches_text, :dependency_links_text, :bot_logins_text))
    @project.configure_effects(
      enabled: project_configuration_params[:effects_enabled],
      allowed_kinds: project_configuration_params[:allowed_effect_kinds]
    ) if project_configuration_params.key?(:effects_enabled)
    @project.errors.add(:base, "This project changed while you were editing. Review your changes and submit again.")
    render :edit, status: :conflict
  end

  def create
    project = Projects::Create.call(
      actor: current_user,
      organization: current_organization,
      provider_repository_id: project_params.fetch(:repository_id),
      development_mode: project_params.fetch(:development_mode, "automatic")
    )
    redirect_to project_path(project), notice: "Project created."
  rescue ActiveRecord::RecordInvalid
    redirect_to github_repositories_path, alert: "Choose a supported development mode."
  rescue KeyError
    redirect_to github_repositories_path, alert: "Choose a repository."
  rescue Projects::Create::AlreadyExists
    redirect_to github_repositories_path, alert: "That repository already has a write-enabled project. Choose observation only to create another project."
  rescue Github::AuthenticationRequired, Github::RepositoryUnavailable
    redirect_to github_repositories_path, alert: "Dirigent could not confirm current access to that repository. Reconnect GitHub or choose another repository."
  rescue Github::PermissionDenied
    redirect_to github_repositories_path, alert: "GitHub did not grant access to that repository."
  rescue Github::RateLimited
    redirect_to github_repositories_path, alert: "GitHub's rate limit was reached. Try again later."
  rescue Github::Unavailable, Github::Rejected
    redirect_to github_repositories_path, alert: "GitHub is temporarily unavailable. Try again later."
  end

  private

  def set_project
    @project = current_organization.projects.includes(:repository_binding).find(params[:id])
  end

  def project_configuration_params
    params.expect(project: [ :development_mode, :publication_readiness, :name, :lock_version, :effects_enabled, :excluded_authors_text, :excluded_labels_text, :effect_pull_requests_text, :branch_update_strategy, :branch_update_conflicts, :branch_update_max_attempts, :branch_update_timeout_seconds, :branch_update_owned_pull_requests_text, :shadow_evidence_sha256, :maintenance_authors_text, :maintenance_labels_text, :maintenance_branches_text, :dependency_links_text, :bot_logins_text, { allowed_effect_kinds: [] } ])
  end

  def project_params
    params.expect(project: [ :repository_id, :development_mode ])
  end
end
