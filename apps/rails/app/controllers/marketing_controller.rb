class MarketingController < ApplicationController
  include MarketingPage
  skip_before_action :require_authentication, only: %i[show privacy robots sitemap]

  def show
    @attribution = WaitlistSignup.attribution_from(params)
    @canonical_path = root_path
  end

  def privacy
    @privacy_contact = Rails.configuration.x.waitlist_privacy_contact
    @canonical_path = privacy_path
  end

  # Only the canonical marketing host invites crawlers; every other host that
  # reaches this application (coordinator origin, previews) is kept out of indexes.
  def robots
    body = if canonical_marketing_host?
      "User-agent: *\nAllow: /\n\nSitemap: #{marketing_origin}#{sitemap_path}\n"
    else
      "User-agent: *\nDisallow: /\n"
    end
    render plain: body
  end

  def sitemap
    @urls = [ root_path, privacy_path ].map { |path| "#{marketing_origin}#{path}" }
    render formats: :xml
  end
end
