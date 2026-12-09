module BroadcastsProjectOperations
  extend ActiveSupport::Concern

  included do
    after_commit :broadcast_project_operations_refresh, on: %i[create update]
  end

  private

  def broadcast_project_operations_refresh
    broadcast_refresh_to [ project, :operations ]
  end
end
