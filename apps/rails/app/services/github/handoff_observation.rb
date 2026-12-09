module Github
  class HandoffObservation
    def self.call(project:, client:)
      new(project, client).call
    end

    def initialize(project, client)
      @project, @client = project, client
      @repository = project.repository_binding&.normalized_full_name
    end

    def call
      publications = @project.publications.where(state: "pending").to_a
      tasks = @project.tasks.select { |task| task.actions.any? { |action| action["state"] == "pending" } }
      return if publications.empty? && tasks.empty?
      @token = ReadAuthorization.call(project: @project, client: @client).fetch(:token)
      publications.each { |publication| observe_publication(publication) }
      tasks.each do |task|
        actions = task.actions.deep_dup
        actions.each { |action| observe_action(task, action) if action["state"] == "pending" }
        task.update!(actions: actions)
      end
    end

    private

    def read(path, missing: false)
      object(@client.handoff_read(access_token: @token, repository: @repository, path: path, missing: missing), optional: missing)
    end

    def object(value, optional: false)
      return value if value.is_a?(Hash) || optional && value.nil?
      raise Unavailable, "github_invalid_response"
    end

    def collection(path, query = {})
      records = []
      1.upto(1000) do |page|
        batch = @client.handoff_read(access_token: @token, repository: @repository, path: path, query: query.merge(per_page: 100, page: page))
        unless batch.is_a?(Array) && batch.all? { |record| record.is_a?(Hash) }
          raise Unavailable, "github_invalid_response"
        end
        records.concat(batch)
        return records if batch.size < 100
      end
      raise ExecutionHandoff::Blocked, "GitHub inspection exceeded its page limit; reduce the history to inspect before retrying handoff"
    end

    def observe_publication(publication)
      # Other closed PRs for the branch are history, not this publication.
      pulls = collection("pulls", head: "#{@repository.split('/').first}:#{publication.branch}", state: "all")
        .select { |pr| pr["state"] == "open" || pr["body"].is_a?(String) && pr["body"].include?(publication.marker) }
      if pulls.any?
        pr = pulls.sole if pulls.size == 1
        head = object(pr["head"]) if pr
        repository = object(head["repo"], optional: true) if head
        unless pr && pr["number"].is_a?(Integer) && pr["number"].positive? && head["ref"] == publication.branch &&
            repository&.fetch("full_name", nil).to_s.casecmp?(@repository) && pr["body"].is_a?(String) && pr["body"].include?(publication.marker)
          raise ExecutionHandoff::Blocked, "Publication for issue ##{publication.issue_number} conflicts with GitHub. Inspect its managed branch and PR before retrying handoff."
        end
        publication.update!(state: "published", pull_request_number: pr.fetch("number"))
        return
      end
      ref = read("git/ref/heads/#{publication.branch.split('/').map { |part| URI.encode_www_form_component(part) }.join('/')}", missing: true)
      if ref.nil?
        publication.update!(state: "not_published")
      elsif object(ref["object"])["sha"] != publication.head_sha
        raise ExecutionHandoff::Blocked, "Unpublished branch #{publication.branch} changed. Preserve it and resolve the collision before retrying handoff."
      end
      # An exact orphan head is settled as a push without a PR. Keep its identity
      # so the replacement's normal fresh recovery can safely discard that branch.
    end

    def authenticated_comment?(comment)
      app = object(comment["performed_via_github_app"], optional: true)
      user = object(comment["user"], optional: true)
      app&.fetch("id", nil).to_s == ENV.fetch("GITHUB_APP_ID", "") && ENV["GITHUB_APP_ID"].present? ||
        user&.fetch("type", nil) == "Bot" && user["login"] == @client.app_bot_login
    end

    def observe_action(task, action)
      number = task.resource_monitor.resource_number
      state = case action.fetch("kind")
      when "repair_pull_request", "update_pull_request", "rebase_pull_request", "promote_pull_request"
        pr = read("pulls/#{number}")
        head = object(pr["head"])["sha"] unless action["kind"] == "promote_pull_request"
        if action["kind"] == "promote_pull_request"
          raise Unavailable, "github_invalid_response" unless [ true, false ].include?(pr["draft"])
          pr["draft"] ? "absent" : "applied"
        elsif head == action["head_sha"]
          "applied"
        elsif head == action["expected_head"]
          "absent"
        end
      when "reply_feedback", "request_guidance", "issue_comment", "publish_review"
        # A review round carries its marker in the review body; replies and
        # guidance in issue or review comments.
        comments = if action["kind"] == "publish_review"
          collection("pulls/#{number}/reviews")
        else
          collection("issues/#{number}/comments") + collection("pulls/#{number}/comments")
        end
        marker = "<!-- dirigent-effect:#{action.fetch('id')} -->"
        unless comments.all? { |comment| comment["body"].is_a?(String) }
          raise Unavailable, "github_invalid_response"
        end
        matching = comments.select { |comment| comment["body"].include?(marker) }
        if matching.empty?
          "absent"
        elsif matching.any? { |comment| authenticated_comment?(comment) }
          "applied"
        end
      when "retry_ci"
        match = /\Aci-retry:([a-f0-9]{40}):(\d+):(\d+)\z/.match(action.fetch("key"))
        if match
          run = read("actions/runs/#{match[2]}")
          raise Unavailable, "github_invalid_response" unless run["run_attempt"].is_a?(Integer)
          "applied" if run["head_sha"] == match[1] && run["run_attempt"] > match[3].to_i
        end
      when "resolve_bot_thread"
        id = action.fetch("key").delete_prefix("thread:") if action.fetch("key").start_with?("thread:")
        if id
          resolved = @client.handoff_thread(access_token: @token, id: id)
          resolved ? "applied" : "absent" if [ true, false ].include?(resolved)
        end
      end
      unless state
        raise ExecutionHandoff::Blocked, "Unresolved #{action.fetch('kind')} on PR ##{number}. Inspect GitHub action #{action.fetch('key').truncate(100)} and retry handoff after its result is confirmed."
      end
      action["state"] = state
    end
  end
end
