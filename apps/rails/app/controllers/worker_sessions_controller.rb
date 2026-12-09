class WorkerSessionsController < ApplicationController
  PER_PAGE = 20

  before_action :set_project
  before_action :require_organization_admin, only: :handoff

  def index
    @connectivity = params[:connectivity].presence_in(%w[connected disconnected])
    @page = [ params.fetch(:page, 1).to_i, 1 ].max
    workers = @project.worker_sessions.where.not(run_id: nil).includes(:project).order(last_seen_at: :desc).to_a
    workers.select! { |worker| worker.connectivity_state == @connectivity } if @connectivity
    offset = (@page - 1) * PER_PAGE
    @has_next_page = workers.length > offset + PER_PAGE
    @workers = workers.slice(offset, PER_PAGE) || []
  end

  def show
    @worker = @project.worker_sessions.find(params[:id])
  end

  def handoff
    worker = @project.worker_sessions.find(params[:id])
    ExecutionHandoff.release!(session: worker)
    redirect_to project_worker_path(@project, worker), notice: "Ownership released. Start the replacement worker with a fresh control root."
  rescue ExecutionHandoff::Blocked => error
    redirect_to project_worker_path(@project, worker), alert: error.message
  end

  private

  def set_project
    @project = find_current_project
  end
end
