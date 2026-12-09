class ProjectStatusChannel < AuthorizedTurboStreamChannel
  def subscribed
    browser_session = authorized_browser_session
    return reject unless browser_session

    project = browser_session.organization.projects.find_by(id: params[:project_id])
    return reject unless project

    stream_if_authorized(project, :operations)
  end
end
