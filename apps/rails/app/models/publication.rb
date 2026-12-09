class Publication < ApplicationRecord
  include BroadcastsProjectOperations

  belongs_to :project
  belongs_to :repository_binding
  belongs_to :task
  belongs_to :resource_monitor
  validates :public_id, presence: true, uniqueness: true
  validates :issue_number, numericality: { only_integer: true, greater_than: 0 }
  validates :pull_request_number, numericality: { only_integer: true, greater_than: 0 }, allow_nil: true
  validates :pull_request_number, presence: true, if: -> { state == "published" }
  validates :pull_request_number, absence: true, unless: -> { state == "published" }
  validates :state, inclusion: { in: %w[pending published not_published] }
  validates :issue_completion_state, inclusion: { in: %w[awaiting_merge closed_unmerged recovery_required completed] }
  validates :branch, :base_ref, :marker, :attempt_id, presence: true
  validates :expected_head, format: { with: /\A(?:[0-9a-f]{40})?\z/ }
  validates :head_sha, format: { with: /\A[0-9a-f]{40}\z/ }

  def url
    "https://github.com/#{repository_binding.full_name}/pull/#{pull_request_number}" if pull_request_number
  end
end
