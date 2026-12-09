class ResourceDependency < ApplicationRecord
  belongs_to :project
  belongs_to :prerequisite, class_name: "ResourceMonitor"
  belongs_to :dependent, class_name: "ResourceMonitor"
  validates :policy, inclusion: { in: %w[succeeded ready merged] }
  validate do
    errors.add(:base, "Dependencies must belong to one project") unless prerequisite.project_id == project_id && dependent.project_id == project_id
  end
end
