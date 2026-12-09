require "test_helper"

class MarketingDiscoverabilityTest < ActionDispatch::IntegrationTest
  CANONICAL = "https://getdirigent.com".freeze

  test "the canonical marketing origin defaults to getdirigent.com" do
    assert_equal CANONICAL, Rails.configuration.x.marketing_origin.origin
  end

  test "landing and privacy pages carry canonical, Open Graph and Twitter metadata on the canonical host" do
    host! "getdirigent.com"

    { root_path => "Dirigent — From GitHub issue to a PR ready for your review",
      privacy_path => "Privacy — Dirigent" }.each do |path, title|
      get path
      assert_response :success
      assert_select "title", text: title
      assert_select "meta[name=robots]", count: 0
      assert_shareable_metadata(path, title)
    end
  end

  test "campaign parameters and alternate hosts never change the canonical URL" do
    host! "dirigent.zmile.hr"
    get root_path(utm_source: "newsletter")

    assert_select "link[rel=canonical][href=?]", "#{CANONICAL}/"
    assert_select "meta[property='og:url'][content=?]", "#{CANONICAL}/"
  end

  test "pages on any other host are marked noindex but keep canonical metadata" do
    [ "dirigent.zmile.hr", "preview.getdirigent.com", "www.example.com" ].each do |host|
      host! host
      [ root_path, privacy_path ].each do |path|
        get path
        assert_response :success
        assert_select "meta[name=robots][content=?]", "noindex, nofollow", count: 1
        assert_select "link[rel=canonical][href=?]", "#{CANONICAL}#{path}"
      end
    end
  end

  test "waitlist responses rendered by the marketing layout keep the same metadata" do
    host! "dirigent.zmile.hr"
    post waitlist_path, params: { email_address: "not-an-email" }

    assert_response :unprocessable_content
    assert_select "link[rel=canonical][href=?]", "#{CANONICAL}/"
    assert_select "meta[name=robots][content=?]", "noindex, nofollow"
  end

  test "the social preview image is served by the application" do
    host! "getdirigent.com"
    get root_path
    image_url = css_select("meta[property='og:image']").first["content"]

    get URI.parse(image_url).path
    assert_response :success
    assert_equal "image/png", response.media_type
    width, height = response.body.byteslice(16, 8).unpack("NN")
    assert_equal [ 1200, 630 ], [ width, height ]
  end

  test "robots on the canonical host allow indexing and point at the sitemap" do
    host! "getdirigent.com"
    get "/robots.txt"

    assert_response :success
    assert_equal "text/plain", response.media_type
    assert_equal "User-agent: *\nAllow: /\n\nSitemap: #{CANONICAL}/sitemap.xml\n", response.body
  end

  test "robots on any other host disallow all crawling" do
    [ "dirigent.zmile.hr", "preview.getdirigent.com", "www.example.com" ].each do |host|
      host! host
      get "/robots.txt"

      assert_response :success
      assert_equal "User-agent: *\nDisallow: /\n", response.body, host
    end
  end

  test "the sitemap is valid XML listing the landing and privacy pages on the canonical origin" do
    [ "getdirigent.com", "dirigent.zmile.hr" ].each do |host|
      host! host
      get "/sitemap.xml"

      assert_response :success
      assert_equal "application/xml", response.media_type
      document = Nokogiri::XML(response.body) { |config| config.strict }
      assert_equal "http://www.sitemaps.org/schemas/sitemap/0.9", document.root.namespace.href
      locations = document.xpath("//s:url/s:loc", "s" => "http://www.sitemaps.org/schemas/sitemap/0.9").map(&:text)
      assert_equal [ "#{CANONICAL}/", "#{CANONICAL}/privacy" ], locations
    end
  end

  private

  def assert_shareable_metadata(path, title)
    url = "#{CANONICAL}#{path}"
    description = css_select("meta[name=description]").first["content"]
    assert description.present?

    assert_select "link[rel=canonical][href=?]", url, count: 1
    assert_select "meta[property='og:type'][content=website]"
    assert_select "meta[property='og:title'][content=?]", title
    assert_select "meta[property='og:description'][content=?]", description
    assert_select "meta[property='og:url'][content=?]", url
    assert_select "meta[property='og:image'][content^=?][content$='.png']", "#{CANONICAL}/assets/social-preview"
    assert_select "meta[property='og:image:width'][content='1200']"
    assert_select "meta[property='og:image:height'][content='630']"
    assert_select "meta[name='twitter:card'][content=summary_large_image]"
    assert_select "meta[name='twitter:title'][content=?]", title
    assert_select "meta[name='twitter:description'][content=?]", description
    assert_select "meta[name='twitter:image'][content=?]", css_select("meta[property='og:image']").first["content"]
    assert_select "link[rel=icon][href='/favicon.svg']"
  end
end
