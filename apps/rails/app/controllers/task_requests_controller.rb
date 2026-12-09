class TaskRequestsController < ApplicationController
  before_action :require_organization_admin

  def create
    project = find_current_project
    Tasks.request_fresh!(project:, actor: current_user)
    redirect_to project_path(project, anchor: "tasks"), notice: "Fresh tasks requested. The worker rechecks each task from current GitHub state."
  end
end
