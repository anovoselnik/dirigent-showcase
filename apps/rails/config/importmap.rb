# Pin npm packages by running ./bin/importmap

# Each layout preloads only its own entry point's modules; see docs/marketing.md.
pin "application", preload: "application"
pin "marketing", preload: "marketing"
pin "marketing/waitlist_controller", preload: "marketing"
pin "@hotwired/turbo-rails", to: "turbo.min.js"
pin "page_refresh", preload: "application"
pin "@hotwired/stimulus", to: "stimulus.min.js"
pin "@hotwired/stimulus-loading", to: "stimulus-loading.js", preload: "application"
pin_all_from "app/javascript/controllers", under: "controllers", preload: "application"
