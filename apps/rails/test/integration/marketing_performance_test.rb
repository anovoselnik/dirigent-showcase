require "test_helper"

# Request-level guard for the budgets measured by bin/marketing-performance.
class MarketingPerformanceTest < ActionDispatch::IntegrationTest
  test "public pages load the marketing entry point without the application controllers" do
    [ root_path, privacy_path ].each do |path|
      get path
      assert_response :success

      document = Nokogiri::HTML5(response.body)
      assert_includes document.at_css('script[type="module"]:not([src])').text, 'import "marketing"'
      preloads = document.css('link[rel="modulepreload"]').map { |link| link["href"] }
      assert preloads.any? { |href| href.start_with?("/assets/marketing/waitlist_controller-") }, "#{path} preloads #{preloads}"
      refute preloads.any? { |href| href.match?(%r{/assets/(controllers/|stimulus-loading|application-)}) },
        "#{path} preloads application modules: #{preloads}"
      assert_equal 1, document.css('link[rel="stylesheet"]').size, "#{path} has one render-blocking stylesheet"
      assert_empty document.css("script[src]:not([type=module]):not([async]):not([defer])"),
        "#{path} has no parser-blocking scripts"
    end
  end

  test "authenticated pages keep the application entry point" do
    get sign_in_path
    assert_response :success

    assert_includes response.body, 'import "application"'
    assert_select 'link[rel="modulepreload"][href^="/assets/controllers/index-"]'
  end
end
