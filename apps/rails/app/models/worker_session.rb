class WorkerSession < ApplicationRecord
  include BroadcastsProjectOperations

  CONNECTED_WITHIN = 2.minutes

  belongs_to :organization
  belongs_to :project
  # Historic sessions from before machine logins have none.
  belongs_to :machine_login, optional: true
  has_many :controller_tokens, dependent: :destroy

  validates :public_id, presence: true, uniqueness: true
  validates :protocol_version, inclusion: { in: [ WorkerContract::V1::Session::PROTOCOL_VERSION ] }, on: :create
  validates :development_mode, inclusion: { in: Project::DEVELOPMENT_MODES }
  validates :client_name, length: { in: 1..64 }
  validates :client_version, length: { in: 1..32 }

  def execution_owner?
    run_id.present? && released_at.nil? && Project.where(id: project_id, execution_session_id: id).exists?
  end

  def current_execution?
    transfer_started_at.nil? && execution_owner?
  end

  def current_task_attempt
    return unless run_id && released_at.nil? && project.execution_session_id == id && current_execution?

    TaskAttempt.joins(:task).where(tasks: { project_id: project_id }, run_id: run_id, status: "running")
      .includes(task: [ :project, :resource_monitor, :task_attempts ]).order(:started_at).last
  end

  def require_current_execution!
    raise WorkerContract::IncompatibleSession unless current_execution?
  end

  def development_policy_current?
    project.development_policy_version == development_policy_version &&
      project.development_mode == development_mode
  end

  def connectivity_state(at: Time.current)
    return "disconnected" if released_at.present?
    last_seen_at >= CONNECTED_WITHIN.ago(at) ? "connected" : "disconnected"
  end
end
