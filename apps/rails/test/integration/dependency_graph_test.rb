require "test_helper"

class DependencyGraphTest < ActiveSupport::TestCase
  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Graph")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "5050", owner: "Acme", name: "Graph", full_name: "Acme/Graph", normalized_full_name: "acme/graph", default_branch: "main", private: true, html_url: "https://github.com/Acme/Graph")
    @monitors = (1..5).to_h do |number|
      # Both resource kinds participate in dependency ordering.
      kind = "pull_request"
      [ number, ResourceMonitor.create!(organization: @organization, project: @project, repository_binding: @binding,
        resource_kind: kind, resource_number: number) ]
    end
    credential = issue_machine_login(@user).login
    @session = create_execution_session!(organization: @organization, project: @project, machine_login: credential, public_id: SecureRandom.uuid,
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "fixture", client_version: "0.3.0",
      development_mode: @project.development_mode, development_policy_version: @project.development_policy_version,
      health_state: "idle", last_seen_at: Time.current)
  end

  test "configured cycle rejection is atomic" do
    @project.update!(dependency_links_text: "pull_request:1 -> pull_request:2 succeeded\npull_request:2 -> pull_request:3 succeeded")
    assert_raises(ActiveRecord::RecordInvalid) { @project.update!(dependency_links_text: "pull_request:1 -> pull_request:2 succeeded\npull_request:2 -> pull_request:1 succeeded") }
    assert_equal 2, @project.resource_dependencies.count
    graph = Dependencies::Graph.new(@project.reload)
    assert_equal 3, graph.position(@monitors[3].id)
    assert_equal [ { "kind" => "pull_request", "number" => 3 } ], graph.context(@monitors[2])["descendants"]
    assert_equal [ { "prerequisite" => { "kind" => "pull_request", "number" => 1 }, "dependent" => { "kind" => "pull_request", "number" => 2 }, "policy" => "succeeded" },
      { "prerequisite" => { "kind" => "pull_request", "number" => 2 }, "dependent" => { "kind" => "pull_request", "number" => 3 }, "policy" => "succeeded" } ],
      @project.dependency_links
  end
end
