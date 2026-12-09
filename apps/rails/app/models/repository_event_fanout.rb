class RepositoryEventFanout < ApplicationRecord
  belongs_to :repository_event
  belongs_to :resource_monitor
end
