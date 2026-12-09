require Rails.root.join("lib/browser_origin")

# The public landing and privacy pages are indexed only on this origin. Their
# canonical, Open Graph and sitemap URLs always use it; any other host (the
# coordinator origin, previews, development) serves robots that disallow
# crawling and marks the pages noindex. Like APP_ORIGIN, boot refuses anything
# but a bare https:// origin.
Rails.application.config.x.marketing_origin =
  BrowserOrigin.parse(ENV.fetch("MARKETING_ORIGIN", "https://getdirigent.com"), name: "MARKETING_ORIGIN")
