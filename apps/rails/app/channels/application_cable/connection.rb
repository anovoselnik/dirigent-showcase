module ApplicationCable
  class Connection < ActionCable::Connection::Base
    identified_by :browser_session_id

    attr_reader :current_browser_session

    def connect
      session = BrowserSession.authenticate(cookies[BrowserSession::COOKIE_NAME])
      reject_unauthorized_connection unless session

      @current_browser_session = session
      self.browser_session_id = session.id
    end
  end
end
