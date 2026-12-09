module Notifications
  class DeliverOutcome
    BASE_DELAY = 30.seconds
    MAX_DELAY = 15.minutes
    STALE_DELIVERY_AFTER = 30.seconds
    NONCE_RECOVERY_WINDOW = 2.minutes

    def self.call(intent:, client: Discord.client, clock: -> { Time.current }, jitter: -> { Random.rand })
      new(intent:, client:, clock:, jitter:).call
    end

    def initialize(intent:, client:, clock:, jitter:)
      @intent = intent
      @client = client
      @clock = clock
      @jitter = jitter
    end

    def call
      return intent unless prepare_attempt

      Discord::ConnectionAccess.call(
        connection: intent.discord_notification_target.discord_connection,
        client: client
      )
      message = client.send_message(
        channel_id: intent.destination_channel_id,
        content: Message.for_intent(intent),
        nonce: intent.provider_nonce,
        enforce_nonce: true,
        allowed_user_ids: Message.allowed_user_ids(intent.message_payload)
      )
      intent.update!(
        state: "delivered",
        provider_message_id: message.id,
        provider_thread_id: intent.destination_thread_id,
        failure_code: nil,
        run_after: nil,
        completed_at: clock.call
      )
      intent
    rescue Discord::AmbiguousDelivery
      record_ambiguous
    rescue Discord::RateLimited => error
      record_retryable("rate_limited", retry_after: error.retry_after)
    rescue Discord::Unavailable
      record_retryable("temporary_failure")
    rescue Discord::AuthenticationRequired
      record_terminal("reconnect_required")
    rescue Discord::BotNotInstalled
      record_terminal("missing_bot")
    rescue Discord::PermissionDenied
      intent.destination_thread_id.present? ? record_thread_fallback : record_terminal("missing_permission")
    ensure
      Rails.logger.info(
        event: "notification_delivery_transition",
        project_id: intent.project_id,
        intent_id: intent.public_id,
        state: intent.state
      )
    end

    private

    attr_reader :intent, :client, :clock, :jitter

    def prepare_attempt
      intent.with_lock do
        return false if intent.state.in?(%w[delivered failed delivering])
        return false if intent.run_after.present? && intent.run_after > clock.call
        return false if intent.attempt_count >= NotificationIntent.delivery_attempt_limit
        if intent.state == "ambiguous" &&
          (intent.delivery_attempted_at.nil? ||
            intent.delivery_attempted_at < clock.call - NONCE_RECOVERY_WINDOW)
          intent.update!(run_after: nil)
          return false
        end

        intent.update!(
          state: "delivering",
          attempt_count: intent.attempt_count + 1,
          delivery_attempted_at: clock.call,
          failure_code: nil,
          run_after: nil
        )
      end
      true
    end

    def record_retryable(code, retry_after: nil)
      if intent.attempt_count >= NotificationIntent.delivery_attempt_limit
        return record_terminal(code)
      end

      run_after = clock.call + retry_delay(retry_after)
      intent.update!(state: "retrying", failure_code: code, run_after: run_after)
      DeliverNotificationIntentJob.set(wait_until: run_after).perform_later(intent.public_id)
      intent
    end

    def record_ambiguous
      run_after = if intent.attempt_count < NotificationIntent.delivery_attempt_limit
        clock.call + retry_delay(nil)
      end
      intent.update!(state: "ambiguous", failure_code: "ambiguous_result", run_after: run_after)
      DeliverNotificationIntentJob.set(wait_until: run_after).perform_later(intent.public_id) if run_after
      intent
    end

    def record_terminal(code)
      intent.update!(state: "failed", failure_code: code, run_after: nil, completed_at: clock.call)
      intent
    end

    def record_thread_fallback
      return record_terminal("missing_permission") if
        intent.attempt_count >= NotificationIntent.delivery_attempt_limit

      intent.project.discord_pull_request_threads.find_by(
        pull_request_number: intent.resource_number,
        thread_channel_id: intent.destination_thread_id
      )&.destroy!
      run_after = clock.call
      intent.update!(
        state: "retrying",
        destination_channel_id: intent.discord_notification_target.reload.channel_id,
        destination_thread_id: nil,
        provider_thread_id: nil,
        failure_code: "missing_permission",
        run_after: run_after
      )
      DeliverNotificationIntentJob.perform_later(intent.public_id)
      intent
    end

    def retry_delay(provider_delay)
      return [ provider_delay.seconds, MAX_DELAY ].min if provider_delay&.positive?

      base = [ BASE_DELAY * (2**(intent.attempt_count - 1)), MAX_DELAY ].min
      adjustment = base * 0.2 * ((jitter.call * 2) - 1)
      [ [ base + adjustment, 0.seconds ].max, MAX_DELAY ].min
    end
  end
end
