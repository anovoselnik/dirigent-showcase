class AuthorizedTurboStreamChannel < Turbo::StreamsChannel
  private

  def authorized_browser_session
    BrowserSession.authorized_by_id(browser_session_id)
  end

  def stream_if_authorized(*streamables)
    stream_name = verified_stream_name_from_params
    expected_stream_name = self.class.verified_stream_name(self.class.signed_stream_name(streamables))

    if stream_name.present? && stream_name == expected_stream_name
      stream_from stream_name
    else
      reject
    end
  end
end
