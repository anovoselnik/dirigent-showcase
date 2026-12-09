class OrganizationStatusChannel < AuthorizedTurboStreamChannel
  def subscribed
    browser_session = authorized_browser_session
    return reject unless browser_session

    organization_status = browser_session.organization.organization_status
    return reject unless organization_status.id == params[:organization_status_id].to_i

    stream_if_authorized(organization_status.organization, :status)
  end
end
