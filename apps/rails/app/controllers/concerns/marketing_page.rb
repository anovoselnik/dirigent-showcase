# Public marketing pages share one layout whose canonical, Open Graph and
# sitemap URLs use the canonical marketing origin. Only requests for that host
# may be indexed; any other host is marked noindex.
module MarketingPage
  extend ActiveSupport::Concern

  included do
    layout "marketing"
    helper_method :marketing_origin, :marketing_canonical_url, :canonical_marketing_host?
  end

  private

  def marketing_origin
    Rails.configuration.x.marketing_origin.origin
  end

  def marketing_canonical_url
    "#{marketing_origin}#{@canonical_path || root_path}"
  end

  def canonical_marketing_host?
    request.host.to_s.downcase == Rails.configuration.x.marketing_origin.host
  end
end
