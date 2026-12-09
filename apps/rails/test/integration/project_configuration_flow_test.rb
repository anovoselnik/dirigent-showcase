require "test_helper"

class ProjectConfigurationFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @admin, = create_foundation_records
    @member = User.create!(email_address: "member@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @organization, user: @member, role: "member")
    @project = Project.create!(organization: @organization, created_by: @admin, name: "Control plane")
    @project.create_repository_binding!(
      organization: @organization,
      provider_repository_id: "6800",
      owner: "Acme",
      name: "Control-plane",
      full_name: "Acme/Control-plane",
      normalized_full_name: "acme/control-plane",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Control-plane"
    )
  end

  test "projects start automatic and an administrator can restrict development authority" do
    sign_in(@admin)
    get edit_project_path(@project)
    assert_select "select[name='project[development_mode]'] option[selected][value='automatic']"
    assert_select "select[name='project[publication_readiness]'] option[selected][value='ready']"
    assert_equal "automatic", @project.development_mode
    assert_equal "automatic", @project.development_mode
    assert @project.effect_allowed?("repair_pull_request")
    patch project_path(@project), params: { project: { lock_version: @project.lock_version, development_mode: "observation_only" } }
    assert_redirected_to project_path(@project)
    assert_equal "observation_only", @project.reload.development_mode
    patch project_path(@project), params: { project: { lock_version: @project.lock_version, development_mode: "" } }
    assert_response :unprocessable_content
    assert_equal "observation_only", @project.reload.development_mode
  end

  test "an administrator chooses whether new pull requests are review ready or draft" do
    sign_in(@admin)
    version = @project.development_policy_version

    patch project_path(@project), params: { project: { lock_version: @project.lock_version, publication_readiness: "draft" } }

    assert_redirected_to project_path(@project)
    assert_equal "draft", @project.reload.publication_readiness
    assert_equal version + 1, @project.development_policy_version

    patch project_path(@project), params: { project: { lock_version: @project.lock_version, publication_readiness: "unknown" } }
    assert_response :unprocessable_content
    assert_select "[role='alert']", text: /valid publication/
  end

  test "branch strategy conflict budget and ownership can change without installation" do
    @project.update!(development_mode: "supervised")
    sign_in(@admin)
    get edit_project_path(@project)
    assert_select "select[name='project[branch_update_strategy]'] option[selected][value='manual']"
    patch project_path(@project), params: { project: {
      lock_version: @project.lock_version, branch_update_strategy: "rebase", branch_update_conflicts: "agent",
      branch_update_max_attempts: "3", branch_update_timeout_seconds: "180", branch_update_owned_pull_requests_text: "131\n132"
    } }
    assert_redirected_to project_path(@project)
    policy = Effects::BranchUpdatePolicy.effective(@project.reload)
    assert_equal "rebase", policy["strategy"]
    assert_equal "agent", policy["conflicts"]
    assert_equal 3, policy["max_attempts"]
    assert_equal [ 131, 132 ], policy["owned_pull_requests"]
    assert_not @project.effect_allowed?("rebase_pull_request")
    patch project_path(@project), params: { project: { lock_version: @project.lock_version, branch_update_max_attempts: "0" } }
    assert_response :unprocessable_content
    assert_select "[role='alert']", text: /1–10 attempts/
  end

  test "an administrator updates project configuration with an optimistic version" do
    sign_in(@admin)

    patch project_path(@project), params: {
      project: {
        name: "Coordinator",
        lock_version: @project.lock_version,
        effects_enabled: "1",
        allowed_effect_kinds: [ "issue_comment" ]
      }
    }

    assert_redirected_to project_path(@project)
    assert_equal "Coordinator", @project.reload.name
    assert_equal({ "enabled" => true, "allowed_kinds" => [ "issue_comment" ] }, @project.effect_policy)
  end

  test "invalid and stale submissions preserve entered values with accessible errors" do
    sign_in(@admin)

    patch project_path(@project), params: {
      project: { name: "", lock_version: @project.lock_version, effects_enabled: "0" }
    }

    assert_response :unprocessable_content
    assert_select "[role='alert'][aria-labelledby='error-summary-title']", text: /Name can't be blank/
    assert_select "input[name='project[name]'][value='']"

    stale_version = @project.reload.lock_version
    @project.update!(name: "Another administrator saved first")
    patch project_path(@project), params: {
      project: { name: "My pending edit", lock_version: stale_version, effects_enabled: "0" }
    }

    assert_response :conflict
    assert_select "[role='alert'][aria-labelledby='error-summary-title']", text: /changed while you were editing/
    assert_select "input[name='project[name]'][value='My pending edit']"
    assert_equal "Another administrator saved first", @project.reload.name
  end

  test "a member cannot edit or update project configuration and tenant identifiers do not enumerate" do
    sign_in(@member)
    get edit_project_path(@project)
    assert_response :forbidden
    assert_select "[role='alert']", text: /cannot perform this action/
    patch project_path(@project), params: { project: { name: "Forbidden", lock_version: @project.lock_version } }
    assert_response :forbidden

    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_admin = User.create!(email_address: "elsewhere@example.com", password: "correct horse battery staple")
    other_project = Project.create!(organization: other_organization, created_by: other_admin, name: "Secret")
    Membership.create!(organization: other_organization, user: other_admin, role: "admin")

    delete session_path
    sign_in(@admin)
    get edit_project_path(other_project)
    assert_response :not_found
    assert_select "[role='alert']", text: /not available/
    patch project_path(other_project), params: { project: { name: "Still secret", lock_version: 0 } }
    assert_response :not_found
  end

  test "an administrator changes observation exclusions without changing effect authority" do
    @project.configure_effects(enabled: true, allowed_kinds: [ "issue_comment" ])
    @project.save!
    sign_in(@admin)
    get edit_project_path(@project)
    assert_select "textarea[name='project[excluded_authors_text]']"
    patch project_path(@project), params: { project: {
      lock_version: @project.lock_version,
      excluded_authors_text: "dependabot[bot]\nrenovate[bot]",
      excluded_labels_text: "hold\nmanual only"
    } }
    assert_redirected_to project_path(@project)
    assert_equal [ "dependabot[bot]", "renovate[bot]" ], @project.reload.selection_policy.fetch("excluded_authors")
    assert_equal [ "hold", "manual only" ], @project.selection_policy.fetch("excluded_labels")
    assert @project.effect_allowed?("issue_comment")
    get project_path(@project, tab: "monitoring")
    assert_select "[data-testid='observation-status']", text: /Tracked pull requests/
  end

  private

  def sign_in(user)
    post session_path, params: {
      email_address: user.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }
    assert_redirected_to dashboard_path
  end
end
