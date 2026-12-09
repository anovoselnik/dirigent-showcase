require "test_helper"

class BranchUpdatesTest < ActiveSupport::TestCase
  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Branch updates")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "1310", owner: "acme", name: "repo", full_name: "acme/repo", normalized_full_name: "acme/repo", default_branch: "main", private: false, html_url: "https://github.com/acme/repo")
    @monitor = @project.resource_monitors.create!(organization: @organization, repository_binding: @binding, resource_kind: "pull_request", resource_number: 131)
  end

  test "target pushes are repository hints and duplicate deliveries coalesce" do
    payload = { "repository" => { "id" => 1310, "full_name" => "acme/repo", "default_branch" => "main" }, "ref" => "refs/heads/release/next", "before" => "b" * 40, "after" => "c" * 40 }
    delivery = SecureRandom.uuid
    first = GithubWebhooks::Accept.call(delivery_id: delivery, event_type: "push", payload: payload)
    assert_equal "accepted", first.status
    repository = @binding.resource_monitors.find_by!(resource_kind: "repository")
    cursor = repository.event_cursor
    assert_equal [ repository.id ], first.monitor_ids
    assert GithubWebhooks::Accept.call(delivery_id: delivery, event_type: "push", payload: payload).duplicate
    assert_equal cursor, repository.reload.event_cursor
    assert_equal 0, @monitor.reload.event_cursor, "the worker, not Rails, decides which PR targets moved"
  end

  test "policy changes hint watched PRs without silently enabling effects" do
    @project.update!(development_mode: "supervised")
    cursor = @monitor.reload.event_cursor
    assert cursor.positive?
    @project.update!(branch_update_strategy: "merge")
    assert_operator @monitor.reload.event_cursor, :>, cursor
    assert_not @project.effect_allowed?("update_pull_request")
    cursor = @monitor.event_cursor
    @project.update!(name: "Renamed")
    assert_equal cursor, @monitor.reload.event_cursor
    @project.branch_update_conflicts = "agent"
    assert_not @project.valid?
    @project.branch_update_max_attempts = 2
    @project.branch_update_timeout_seconds = 120
    assert @project.valid?
  end

  test "automatic defaults are bounded central policy and remain configurable" do
    assert_equal "rebase", @project.branch_update_strategy
    assert_equal "agent", @project.branch_update_conflicts
    assert_equal 3, @project.branch_update_max_attempts
    assert_equal 600, @project.branch_update_timeout_seconds
    @project.effect_policy = @project.effect_policy.merge("branch_update" => { "max_attempts" => 0 })
    assert_not @project.valid?, "effective agent conflicts cannot have an unbounded or zero attempt policy"
    @project.reload
    version = @project.development_policy_version
    @project.update!(branch_update_strategy: "manual")
    assert_equal version + 1, @project.development_policy_version
    assert_equal "manual", @project.branch_update_strategy
    @project.update!(branch_update_strategy: "merge")
    assert_equal "merge", @project.branch_update_strategy
  end
end
