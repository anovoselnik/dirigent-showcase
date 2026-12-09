class DashboardController < ApplicationController
  ACTIVITY_STATUSES = { "active" => %w[running], "waiting" => %w[deferred interrupted], "completed" => %w[completed] }.freeze

  def show
    @organization_status = current_organization.organization_status
    @projects = current_organization.projects.includes(:repository_binding).order(:name)
    @activity = task_scope.order(updated_at: :desc).limit(8)
    @counts = Tasks::Status.counts(tasks)
    attention = Tasks::Status.attention(task_scope).order(updated_at: :desc)
    @attention_count = attention.count
    @attention = attention.limit(4)
    @workers = current_organization.worker_sessions.includes(:project).order(last_seen_at: :desc).limit(4)
    @connected_workers = current_organization.worker_sessions.where(last_seen_at: WorkerSession::CONNECTED_WITHIN.ago..).count
  end

  def activity
    @state = params[:state].presence_in([ *ACTIVITY_STATUSES.keys, "attention", "ready" ])
    scope = task_scope.order(updated_at: :desc)
    scope = case @state
    when "attention" then Tasks::Status.attention(scope)
    when "ready" then scope.merge_ready
    when nil then scope
    else scope.where(status: ACTIVITY_STATUSES.fetch(@state))
    end
    @page = [ params.fetch(:page, 1).to_i, 1 ].max
    records = scope.offset((@page - 1) * 20).limit(21).to_a
    @has_next_page = records.size > 20
    @activity = records.first(20)
  end

  def workers
    @connectivity = params[:connectivity].presence_in(%w[connected disconnected])
    scope = current_organization.worker_sessions.includes(:project).order(last_seen_at: :desc)
    scope = scope.where(last_seen_at: WorkerSession::CONNECTED_WITHIN.ago..) if @connectivity == "connected"
    scope = scope.where(last_seen_at: ...WorkerSession::CONNECTED_WITHIN.ago) if @connectivity == "disconnected"
    @page = [ params.fetch(:page, 1).to_i, 1 ].max
    records = scope.offset((@page - 1) * 20).limit(21).to_a
    @has_next_page = records.size > 20
    @workers = records.first(20)
  end

  private

  def tasks
    Task.where(project_id: current_organization.projects.select(:id))
  end

  def task_scope
    tasks.includes(:task_attempts, project: :execution_session, resource_monitor: :project)
  end
end
