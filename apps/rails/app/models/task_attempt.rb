class TaskAttempt < ApplicationRecord
  belongs_to :task
  validates :public_id, presence: true, uniqueness: true
  validates :run_id, presence: true
  validates :status, inclusion: { in: Task::STATUSES }
  validates :summary, length: { maximum: 1000 }
end
