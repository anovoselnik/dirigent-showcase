require "application_system_test_case"
require "base64"

class WaitlistSignupSystemTest < ApplicationSystemTestCase
  test "a visitor joins on desktop and mobile with durable duplicate-safe success" do
    [ [ 1280, 900 ], [ 390, 844 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit root_path
      assert_text "From GitHub issue to a PR ready for your review."
      assert_selector "#waitlist button", text: "Join the waitlist"
      assert_operator find("#waitlist button").evaluate_script("this.getBoundingClientRect().bottom"), :<=, height
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width
      within("#waitlist") do
        fill_in "Email address", with: "visitor@example.com"
        click_button "Join the waitlist"
      end
      assert_selector "[role=status]", text: "You’re on the list."
      assert_equal 1, WaitlistSignup.where(email_address: "visitor@example.com").count
      assert_selector "[role=status]:focus"
      page.save_screenshot(Rails.root.join("tmp/screenshots/waitlist-#{width}.png"))
    end
  end

  test "illustrative workflow stays readable and keyboard navigable without scripts or motion" do
    browser = page.driver.browser
    browser.execute_cdp("Emulation.setEmulatedMedia", features: [ { name: "prefers-reduced-motion", value: "reduce" } ])
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: true)

    [ [ 1280, 900 ], [ 390, 844 ], [ 320, 740 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit root_path
      find(".marketing-header a[href='#how-it-works']").send_keys(:enter)
      assert_selector "#how-it-works:target"
      assert_text /How it works \/ Illustrative example/i
      assert_selector ".marketing-workflow > li", count: 6
      assert_text "Review → fix → review again"
      assert_text "You decide whether and when to merge."
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width

      # Capture the introduction and every stage at each viewport size so long
      # mobile sequences and the final readiness evidence are not cropped away.
      page.save_screenshot(Rails.root.join("tmp/screenshots/workflow-#{width}-intro.png"))
      bounds = browser.execute_cdp("Page.getLayoutMetrics").fetch("cssContentSize")
      screenshot = browser.execute_cdp("Page.captureScreenshot",
        captureBeyondViewport: true, clip: bounds.merge("scale" => 1))
      File.binwrite(Rails.root.join("tmp/screenshots/workflow-#{width}-full.png"),
        Base64.decode64(screenshot.fetch("data")))
      # Re-find each stage: the full-page capture above can invalidate node
      # references Chrome handed out earlier, which surfaces as a stale node
      # error on the next visibility check.
      all(".marketing-workflow > li").count.times do |index|
        step = find(".marketing-workflow > li:nth-child(#{index + 1})")
        step.scroll_to(:top)
        assert step.visible?
        page.save_screenshot(Rails.root.join("tmp/screenshots/workflow-#{width}-step-#{index + 1}.png"))
      end

      find(".marketing-workflow-handoff a").send_keys(:enter)
      assert_selector "#waitlist:target"
      within("#waitlist") do
        fill_in "Email address", with: "workflow-#{width}@example.com"
        click_button "Join the waitlist"
      end
      # Without scripts the submission is a full page load. The page being left
      # also has hidden status nodes, so wait for the redirect's document before
      # querying, or a lookup can land on a node the load is replacing.
      assert_current_path(/#waitlist-status\z/, url: true)
      assert_selector "[role=status]", text: "You’re on the list."
      assert WaitlistSignup.exists?(email_address: "workflow-#{width}@example.com")
    end
  ensure
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: false)
    browser.execute_cdp("Emulation.setEmulatedMedia", features: [])
  end

  test "benefits FAQ and closing signup work by keyboard on desktop and mobile" do
    [ [ 1280, 900 ], [ 390, 844 ], [ 320, 740 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit root_path
      find(".marketing-header a[href='#faq']").send_keys(:enter)
      assert_selector "#faq:focus"
      assert_operator find("#faq").evaluate_script("this.getBoundingClientRect().top"), :<, height
      assert_selector "#faq h3", count: 5
      assert_text "What happens after I join the waitlist?"
      assert_selector "#benefits .marketing-cards > li", count: 3
      assert_selector "#integrations dt", count: 4
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width
      %w[benefits integrations faq join].each do |section|
        page.scroll_to(find("##{section}"), align: :top)
        page.save_screenshot(Rails.root.join("tmp/screenshots/details-#{width}-#{section}.png"))
      end

      # Tab from the closing email field to its button and submit with Enter.
      within("#closing-waitlist") do
        fill_in "Email address", with: "closing-#{width}@example.com"
        find_field("Email address").send_keys(:tab)
        assert_selector "button:focus", text: "Join the waitlist"
        find("button").send_keys(:enter)
        # The submitted form also has a role=status pending node that the
        # response replaces, so wait for the confirmation only it renders.
        assert_selector "#closing-waitlist-status[role=status]:focus", text: "You’re on the list."
      end
      assert WaitlistSignup.exists?(email_address: "closing-#{width}@example.com")
      assert_selector "#waitlist button", text: "Join the waitlist"

      # A second signup through the other form is harmless. Check it once so the
      # run stays inside the five-per-minute rate limit.
      next unless width == 1280
      within("#waitlist") do
        fill_in "Email address", with: "closing-#{width}@example.com"
        click_button "Join the waitlist"
        assert_selector "#waitlist-status[role=status]", text: "You’re on the list."
      end
      assert_equal 1, WaitlistSignup.where(email_address: "closing-#{width}@example.com").count
    end
  end

  test "landing page fits phone, tablet and desktop widths and shows focus in keyboard order" do
    tab_order = [
      ".marketing-skip",
      ".marketing-header .marketing-brand",
      ".marketing-header nav a[href='#how-it-works']",
      ".marketing-header nav a[href='#faq']",
      ".marketing-header nav a[href='#{sign_in_path}']",
      "#waitlist input[type=email]",
      "#waitlist button",
      ".marketing-workflow-handoff a[href='#waitlist']",
      "#closing-waitlist input[type=email]",
      "#closing-waitlist button",
      ".marketing-footer a[href='#{privacy_path}']",
      ".marketing-footer a[href='#{sign_in_path}']"
    ]

    [ [ 320, 740 ], [ 390, 844 ], [ 768, 1024 ], [ 1280, 900 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit root_path
      assert_selector "h1", text: "From GitHub issue to a PR ready for your review."
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width
      page.save_screenshot(Rails.root.join("tmp/screenshots/landing-#{width}.png"))

      # The expected order must name every tabbable control on the page, so a
      # new link or field cannot slip in without a focus check.
      tabbable = page.evaluate_script(<<~JS)
        Array.from(document.querySelectorAll("a[href], button, input:not([type=hidden]), select, textarea, [tabindex]"))
          .filter((el) => el.tabIndex >= 0 && !el.disabled && !el.closest("[inert], [hidden]"))
          .map((el) => #{tab_order.to_json}.findIndex((selector) => el.matches(selector)))
      JS
      assert_equal (0...tab_order.size).to_a, tabbable, "tabbable elements at #{width}px differ from the expected order"

      tab_order.each do |selector|
        page.send_keys(:tab)
        focus = page.evaluate_script(<<~JS)
          (() => {
            const el = document.activeElement;
            const style = getComputedStyle(el);
            const rect = el.getBoundingClientRect();
            return {
              expected: el === document.querySelector(#{selector.to_json}),
              focusVisible: el.matches(":focus-visible"),
              outline: style.outlineStyle !== "none" && parseFloat(style.outlineWidth) > 0,
              boxShadow: style.boxShadow !== "none",
              inViewport: rect.width > 0 && rect.height > 0 && rect.bottom > 0 && rect.top < innerHeight && rect.left >= 0 && rect.right <= innerWidth
            };
          })()
        JS
        assert focus["expected"], "Tab did not reach #{selector} at #{width}px"
        assert focus["focusVisible"], "#{selector} is not :focus-visible at #{width}px"
        assert focus["outline"] || focus["boxShadow"], "#{selector} has no visible focus indicator at #{width}px"
        assert focus["inViewport"], "#{selector} is focused outside the viewport at #{width}px"
      end
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width
    end
  end

  test "server validation is accessible and permits retry" do
    visit root_path
    # Bypass native validation to exercise the real server response in Turbo.
    # Find the form first so the script runs against the loaded landing page.
    find("#waitlist form").execute_script("this.noValidate = true")
    within("#waitlist") do
      fill_in "Email address", with: "invalid"
      click_button "Join the waitlist"
      assert_selector "#signup-error:focus", text: /Enter a valid email/
      fill_in "Email address", with: "retry@example.com"
      click_button "Join the waitlist"
    end
    assert_selector "#waitlist-status[role=status]", text: "You’re on the list."
    assert WaitlistSignup.exists?(email_address: "retry@example.com")
  end

  test "signup outcomes are announced and focused with scripts enabled" do
    assert_signup_outcomes_announced("announce-js@example.com")
  end

  test "signup outcomes are announced and focused with scripts disabled" do
    browser = page.driver.browser
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: true)
    assert_signup_outcomes_announced("announce-nojs@example.com")
  ensure
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: false)
  end

  test "privacy page fits every width and returns to landing sections without scripts" do
    browser = page.driver.browser
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: true)

    [ [ 320, 740 ], [ 390, 844 ], [ 768, 1024 ], [ 1280, 900 ] ].each do |width, height|
      page.current_window.resize_to(width, height)
      visit privacy_path
      assert_selector "h1", text: "What happens when you join the waitlist"
      assert_selector ".marketing-privacy section h2", count: 4
      assert_text "We use your email address only to send you Dirigent access updates."
      assert_text "Deletion removes your signup from the live database."
      assert_operator page.evaluate_script("document.documentElement.scrollWidth"), :<=, width
      page.save_screenshot(Rails.root.join("tmp/screenshots/privacy-#{width}.png"))

      within(".marketing-header") do
        assert_link "How it works", href: root_path(anchor: "how-it-works")
        assert_link "FAQ", href: root_path(anchor: "faq")
        find_link("FAQ").send_keys(:enter)
      end
      assert_current_path root_path
      assert_selector "#faq:target"
      assert_text "What happens after I join the waitlist?"

      visit privacy_path
      within(".marketing-header") { click_link "How it works" }
      assert_current_path root_path
      assert_selector "#how-it-works:target"

      visit privacy_path
      click_link "Back to the waitlist"
      assert_current_path root_path
      assert_selector "#waitlist:target"
    end
  ensure
    browser.execute_cdp("Emulation.setScriptExecutionDisabled", value: false)
  end

  test "public navigation and authenticated overview stay separate" do
    _organization, user, = create_foundation_records
    visit root_path
    within(".marketing-header") { click_on "Sign in" }
    # The landing page has its own email fields; fill in the sign-in form only
    # once its page has loaded.
    assert_current_path sign_in_path
    fill_in "Email", with: user.email_address
    fill_in "Password", with: "correct horse battery staple"
    click_on "Sign in →"
    assert_current_path dashboard_path
    assert_selector ".user-account", text: user.email_address
    assert_no_selector "link[href*='marketing']", visible: :all
    # Turbo updates the URL just before it swaps the page, so wait for the
    # navigation's active item, which only the new page renders, before the
    # next click; otherwise it can land on the page being replaced.
    within(".primary-nav") { click_on "Projects" }
    assert_selector ".primary-nav [aria-current=page]", text: "Projects"
    within(".primary-nav") { click_on "Overview" }
    assert_current_path dashboard_path
    assert_selector ".primary-nav [aria-current=page]", text: "Overview"
    # The overview was visited before, so Turbo first shows its cached preview,
    # which the response then replaces; sign out only from the rendered page.
    assert_no_selector "html[data-turbo-preview]", visible: :all
    click_on "Sign out"
    assert_current_path sign_in_path
    visit dashboard_path
    assert_current_path sign_in_path
    visit root_path
    assert_selector "h1", text: "From GitHub issue to a PR ready for your review."
  end

  test "pending submission announces progress and a network failure permits retry" do
    visit root_path
    page.execute_script <<~JS
      const originalFetch = window.fetch;
      window.fetch = (input, options) => {
        if (new URL(input.url || input, location.href).pathname !== "/waitlist") return originalFetch(input, options);
        return new Promise((_resolve, reject) => {
          window.failWaitlistRequest = () => {
            window.fetch = originalFetch;
            reject(new TypeError("Simulated offline request"));
          };
        });
      };
    JS
    within("#waitlist") do
      fill_in "Email address", with: "retry@example.com"
      click_button "Join the waitlist"
      assert_selector "[aria-busy=true] [role=status]", text: "Saving your signup…"
      assert_button "Joining…", disabled: true
      assert_not WaitlistSignup.exists?(email_address: "retry@example.com")
      page.execute_script "window.failWaitlistRequest()"
      assert_selector "[role=alert]:focus", text: /couldn’t reach the server/
      assert_button "Join the waitlist", disabled: false
      click_button "Join the waitlist"
      assert_selector "[role=status]", text: "You’re on the list."
    end
    assert WaitlistSignup.exists?(email_address: "retry@example.com")
  end

  private

  # Success, a duplicate and an invalid address each render inside a live
  # region and leave focus on the outcome or the field to correct. Three
  # submissions stay inside the five-per-minute rate limit. Outcomes are found
  # from the document because a submission without scripts replaces the page.
  # They are found by ids only the response renders: the submitted page also
  # has a hidden pending status, and matching it while the full page load
  # replaces the document checks a node that no longer belongs to it.
  def assert_signup_outcomes_announced(email)
    2.times do
      visit root_path
      within("#waitlist") do
        fill_in "Email address", with: email
        click_button "Join the waitlist"
      end
      assert_live_region find("#waitlist #waitlist-status", text: "You’re on the list.")
      assert_selector "#waitlist [role=status]:focus", text: "You’re on the list."
    end
    assert_equal 1, WaitlistSignup.where(email_address: email).count

    # The browser accepts an address without a dotted domain; the server does not.
    visit root_path
    within("#waitlist") do
      fill_in "Email address", with: email.delete_suffix(".com")
      click_button "Join the waitlist"
    end
    assert_live_region find("#waitlist #signup-error", text: /Enter a valid email/)
    assert_selector "#email_address[aria-invalid=true][aria-describedby~=signup-error]"
    assert_selector "#email_address:focus, #signup-error:focus"
    assert_not WaitlistSignup.exists?(email_address: email.delete_suffix(".com"))
  end

  def assert_live_region(element)
    assert element.evaluate_script("Boolean(this.closest('[role=status], [aria-live]'))"),
      "Expected #{element.text.inspect} to render inside a role=status or aria-live region"
  end
end
