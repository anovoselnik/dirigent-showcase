module Worker
  module V1
    class HeartbeatsController < BaseController
      def create
        render json: WorkerContract::V1::Heartbeat.record!(session: worker_session!, attributes: heartbeat_attributes)
      rescue ActiveRecord::RecordNotFound
        render_worker_error(:not_found, "not_found", "Worker session is not available to this machine login")
      end

      private

      def heartbeat_attributes
        {
          health_state: params.require(:health_state),
          execution_blocker: params[:execution_blocker],
          lifecycle_tasks: Array(params[:lifecycle_tasks]).map { |task| task.permit(:attempt_id, :stage).to_h }
        }
      end
    end
  end
end
