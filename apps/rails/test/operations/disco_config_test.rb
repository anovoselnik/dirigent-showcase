require "minitest/autorun"
require "json"

class DiscoConfigTest < Minitest::Test
  def test_public_web_service_runs_the_rails_coordinator
    root = File.expand_path("../../../..", __dir__)
    services = JSON.parse(File.read(File.join(root, "disco.json"))).fetch("services")
    web = services.fetch("web")

    assert_equal "rails", web.fetch("image")
    assert_equal "./bin/thrust ./bin/rails server", web.fetch("command")
    assert_equal 80, web.fetch("port")
    assert_equal({ "command" => "curl --fail --silent http://127.0.0.1/ready >/dev/null || exit 1" },
      web.fetch("health"))
    assert_equal [ { "name" => "rails-storage", "destinationPath" => "/rails/storage" } ],
      web.fetch("volumes")
    refute services.key?("rails-web")
  end

  def test_browser_product_builds_and_deploys_from_the_rails_image_without_node
    root = File.expand_path("../../../..", __dir__)
    config = JSON.parse(File.read(File.join(root, "disco.json")))

    assert_equal [ "rails" ], config.fetch("images").keys
    assert_equal "apps/rails/Dockerfile", config.dig("images", "rails", "dockerfile")
    config.fetch("services").each do |name, service|
      assert_equal "rails", service.fetch("image"), "#{name} uses the Rails image"
    end
    refute_match(/\b(?:node|nodejs|npm|npx|yarn|pnpm|corepack|nginx|vite)\b/i,
      File.read(File.join(root, "apps/rails/Dockerfile")))

    %w[package.json package-lock.json pnpm-lock.yaml pnpm-workspace.yaml yarn.lock .node-version .nvmrc
      apps/web apps/api apps/rails/package.json apps/rails/node_modules].each do |path|
      refute File.exist?(File.join(root, path)), "#{path} reintroduces a Node browser build"
    end
    assert_empty Dir.glob(File.join(root, "**/vite.config.*")) + Dir.glob(File.join(root, "**/nginx*.conf"))
  end
end
