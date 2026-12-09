require "test_helper"

class WaitlistSignupTest < ActionDispatch::IntegrationTest
  setup do
    ActionController::Base.allow_forgery_protection = true
  end

  teardown do
    ActionController::Base.allow_forgery_protection = false
  end

  test "public page offers an email-only signup and isolated marketing assets" do
    get root_path
    assert_response :success
    assert_select "h1", text: "From GitHub issue to a PR ready for your review."
    assert_select "form[action=?] input[type=email][maxlength='254']", waitlist_path
    assert_select "link[rel=stylesheet][href*='marketing']", count: 1
    assert_select "link[rel=stylesheet][href*='/assets/application']", count: 0
    assert_select "footer nav[aria-label='Footer']"
    assert_select "#access-updates", text: "We’ll use your email for Dirigent access updates."
    # Sign-in has the application layout's assets, which a Turbo visit can only
    # reach by reloading the page after rendering nothing.
    assert_select "a[href=?]", sign_in_path, count: 2
    assert_select "a[href=?][data-turbo=false]", sign_in_path, count: 2
  end

  test "benefits integrations and FAQ are readable server-rendered HTML with unique ids" do
    get root_path
    assert_select "#benefits .marketing-cards > li", count: 3
    assert_select "#benefits h3", text: "Ready issues become verified PRs"
    assert_select "#benefits h3", text: "Opening the PR isn’t the finish line"
    assert_select "#benefits h3", text: "Decisions come back to you"
    assert_select "#integrations dt", count: 4
    [ "Dirigent worker", "Coding agents: Codex or Claude", "GitHub", "Discord notifications" ].each do |name|
      assert_select "#integrations dt", text: name
    end
    assert_select "#faq h3", count: 5
    assert_select "#faq section[aria-labelledby=faq-waitlist] p", text: /let you know when access becomes available/
    assert_select "#faq details, #faq [hidden]", count: 0
    assert_select ".marketing-header a[href='#faq']"
    # Random per-request CSRF tokens can spell a forbidden word by chance.
    copy = response.body.gsub(/(name="csrf-token" content|name="authenticity_token" value)="[^"]*"/, '\\1=""')
    assert_no_match(/pric|launch date|invitation|queue position|hosted/i, copy)

    ids = css_select("[id]").map { |node| node["id"] }
    assert_equal ids.uniq, ids
    assert_select "form[action=?]", waitlist_path, count: 2
    assert_select "#closing-waitlist input[type=email][aria-describedby='closing-access-updates']"
    assert_select "label[for='closing-email_address']", text: "Email address"
  end

  test "closing signup uses the same endpoint and returns feedback to its own form" do
    assert_difference "WaitlistSignup.count", 1 do
      submit_email("closing@example.com", signup_form: "closing-waitlist")
      assert_redirected_to root_path(anchor: "closing-waitlist-status")
    end
    follow_redirect!
    assert_select "#waitlist [role=status]", text: /You’re on the list/
    assert_select "#closing-waitlist [role=status][data-waitlist-target=feedback]", text: /You’re on the list/
    assert_select "#waitlist [data-waitlist-target=feedback]", count: 0

    submit_email("invalid", signup_form: "closing-waitlist")
    assert_response :unprocessable_content
    assert_select "#closing-signup-error[role=alert]", text: /Enter a valid email/
    assert_select "#closing-email_address[aria-invalid=true][aria-describedby='closing-access-updates closing-signup-error']"
    assert_select "#signup-error", count: 0
    assert_select "#email_address[aria-invalid=false]"

    submit_email("fallback@example.com", signup_form: "elsewhere")
    assert_redirected_to root_path(anchor: "waitlist-status")
  end

  test "signing up again through the second form is harmless" do
    submit_email("Visitor@example.com")
    assert_no_difference "WaitlistSignup.count" do
      submit_email(" visitor@EXAMPLE.com", signup_form: "closing-waitlist")
      assert_redirected_to root_path(anchor: "closing-waitlist-status")
    end
    follow_redirect!
    assert_select "#closing-waitlist [role=status]", text: /You’re on the list/
  end

  test "signup persists normalized email without provisioning identity or credentials" do
    assert_equal "PostgreSQL", WaitlistSignup.connection.adapter_name
    counts = [ User, Organization, BrowserSession, MachineLogin, WorkerSession ].map(&:count)
    assert_difference "WaitlistSignup.count", 1 do
      submit_email("  Visitor@Example.COM  ")
      assert_redirected_to root_path(anchor: "waitlist-status")
    end
    # Read afresh from PostgreSQL, rather than relying on the request's model.
    WaitlistSignup.uncached do
      assert_equal "visitor@example.com", WaitlistSignup.order(:id).last.email_address
    end
    assert_equal counts, [ User, Organization, BrowserSession, MachineLogin, WorkerSession ].map(&:count)
    follow_redirect!
    assert_select "[role=status]", text: /You’re on the list/
    assert_no_match "visitor@example.com", response.body
  end

  test "duplicates have the same success response and one durable record" do
    submit_email("Visitor@example.com")
    follow_redirect!
    message = css_select("[role=status]").map(&:text).join
    assert_no_difference "WaitlistSignup.count" do
      submit_email(" VISITOR@EXAMPLE.COM ")
      follow_redirect!
      assert_equal message, css_select("[role=status]").map(&:text).join
    end
  end

  test "duplicate signups never raise database errors or log the submitted email" do
    email = "synthetic-#{SecureRandom.hex(4)}@example.com"
    failures = []
    log = StringIO.new
    capture = ActiveSupport::Logger.new(log, level: :debug)
    subscriber = ActiveSupport::Notifications.subscribe("sql.active_record") do |event|
      failures << event.payload[:exception]&.first if event.payload[:exception]
    end
    Rails.logger.broadcast_to(capture)
    begin
      assert_difference "WaitlistSignup.count", 1 do
        3.times do
          submit_email(email.upcase)
          assert_redirected_to root_path(anchor: "waitlist-status")
        end
      end
    ensure
      Rails.logger.stop_broadcasting_to(capture)
      ActiveSupport::Notifications.unsubscribe(subscriber)
    end

    # A uniqueness violation would be logged by PostgreSQL with the key value.
    assert_empty failures
    assert_match "WaitlistSignup Register", log.string
    assert_match "[FILTERED]", log.string
    assert_no_match email, log.string.downcase
  end

  test "registration returns the stored record for new and existing addresses" do
    first = WaitlistSignup.register!(" Visitor@Example.com ")
    assert_predicate first, :persisted?
    assert_equal "visitor@example.com", first.email_address
    assert_no_difference "WaitlistSignup.count" do
      assert_equal first, WaitlistSignup.register!("VISITOR@example.com")
    end
  end

  test "database enforces uniqueness and normalization independently of validation" do
    WaitlistSignup.create!(email_address: "visitor@example.com")
    assert_raises ActiveRecord::RecordNotUnique do
      WaitlistSignup.transaction(requires_new: true) do
        WaitlistSignup.new(email_address: "visitor@example.com").save!(validate: false)
      end
    end
    assert_raises ActiveRecord::StatementInvalid do
      WaitlistSignup.transaction(requires_new: true) do
        # Hash-based updates still apply the model's normalizes declaration.
        # Send SQL directly to exercise the PostgreSQL check constraint itself.
        WaitlistSignup.connection.execute <<~SQL
          UPDATE waitlist_signups
          SET email_address = 'UPPER@example.com'
          WHERE email_address = 'visitor@example.com'
        SQL
      end
    end
  end

  test "invalid structured oversized and honeypot requests never persist" do
    [ "", "no-at-sign", "a@localhost", "a" * 255 + "@example.com", [ "a@example.com" ], { value: "a@example.com" } ].each do |email|
      Rails.cache.clear
      assert_no_difference "WaitlistSignup.count" do
        submit_email(email)
        assert_response :unprocessable_content
        assert_select "#signup-error[role=alert]", text: /Enter a valid email/
        assert_select "input[aria-invalid=true][aria-describedby*='signup-error']"
      end
    end
    assert_no_difference "WaitlistSignup.count" do
      submit_email("bot@example.com", website: "https://spam.example")
      assert_response :unprocessable_content
    end
  end

  test "CSRF is required and rate limits include rejected requests" do
    assert_no_difference "WaitlistSignup.count" do
      post waitlist_path, params: { email_address: "visitor@example.com" }
      assert_response :unprocessable_content
      5.times do
        submit_email("invalid")
        assert_response :unprocessable_content
      end
      submit_email("visitor@example.com")
      assert_response :too_many_requests
      assert_equal "60", response.headers["Retry-After"]
      assert_select "[role=alert]", text: /wait a minute/
    end
    travel 61.seconds do
      submit_email("visitor@example.com")
      assert_response :see_other
    end
  end

  test "PostgreSQL write failure offers retry without claiming success" do
    connection = WaitlistSignup.connection
    connection.execute <<~SQL
      CREATE FUNCTION reject_waitlist_test_insert() RETURNS trigger LANGUAGE plpgsql AS $$
      BEGIN RAISE EXCEPTION 'simulated unavailable storage'; END; $$;
      CREATE TRIGGER reject_waitlist_test_insert BEFORE INSERT ON waitlist_signups
      FOR EACH ROW EXECUTE FUNCTION reject_waitlist_test_insert();
    SQL
    begin
      assert_no_difference "WaitlistSignup.count" do
        submit_email("visitor@example.com")
        assert_response :service_unavailable
        assert_select "[role=alert]", text: /couldn’t save your signup.*try again/
        assert_select "[role=status]", text: /You’re on the list/, count: 0
      end
    ensure
      connection.execute "DROP TRIGGER reject_waitlist_test_insert ON waitlist_signups"
      connection.execute "DROP FUNCTION reject_waitlist_test_insert()"
    end
    submit_email("visitor@example.com")
    assert_response :see_other
    assert_equal 1, WaitlistSignup.where(email_address: "visitor@example.com").count
  end

  test "only bounded allowlisted campaign fields are carried into a signup" do
    get root_path, params: {
      utm_source: " Newsletter ", utm_medium: "email", utm_campaign: "launch-2026",
      utm_term: "private", ref: "friend@example.com", gclid: "tracking-id"
    }
    assert_select "form input[type=hidden][name=utm_source][value=newsletter]"
    assert_select "form input[type=hidden][name=utm_campaign][value=launch-2026]"
    assert_select "form input[type=hidden][name=utm_term], form input[type=hidden][name=ref], form input[type=hidden][name=gclid]", count: 0

    submit_email("visitor@example.com", utm_source: " Newsletter ", utm_medium: "email", utm_campaign: "launch-2026",
      utm_term: "private", ref: "friend@example.com")
    assert_response :see_other
    signup = WaitlistSignup.find_by!(email_address: "visitor@example.com")
    assert_equal({ "utm_source" => "newsletter", "utm_medium" => "email", "utm_campaign" => "launch-2026" },
      signup.attributes.slice(*WaitlistSignup::ATTRIBUTION_FIELDS))
    assert_equal %w[created_at email_address id updated_at utm_campaign utm_medium utm_source], signup.attributes.keys.sort
  end

  test "attribution that could carry personal data or unbounded text is dropped without blocking signup" do
    get root_path, params: { utm_source: "friend@example.com", utm_campaign: "https://example.com/?email=a@b.co" }
    assert_select "form input[type=hidden][name^=utm_]", count: 0

    submit_email("visitor@example.com", utm_source: "friend@example.com", utm_medium: "a" * 65, utm_campaign: [ "launch" ],
      headers: { "Referer" => "https://mail.example/inbox?to=visitor@example.com" })
    assert_response :see_other
    signup = WaitlistSignup.find_by!(email_address: "visitor@example.com")
    assert_equal [ nil, nil, nil ], signup.attributes.values_at(*WaitlistSignup::ATTRIBUTION_FIELDS)
    assert_no_match "example.com/", signup.attributes.values.compact.map(&:to_s).join(" ")

    submit_email("VISITOR@example.com", utm_source: "later")
    assert_nil signup.reload.utm_source, "a repeat signup keeps its original attribution"
  end

  test "database rejects attribution outside the allowlisted token format" do
    [ "friend@example.com", "Upper", "a" * 65, "" ].each do |value|
      assert_raises ActiveRecord::StatementInvalid do
        WaitlistSignup.transaction(requires_new: true) do
          WaitlistSignup.new(email_address: "visitor@example.com", utm_source: value).save!(validate: false)
        end
      end
    end
  end

  test "privacy page explains collected data, storage and deletion with the configured contact" do
    with_privacy_contact("privacy@operator.example") do
      get privacy_path
    end
    assert_response :success
    assert_select "title", text: "Privacy — Dirigent"
    assert_select "h1", text: "What happens when you join the waitlist"
    assert_select "h2", text: "Purpose"
    assert_select "li", text: /email address, with surrounding spaces removed/
    assert_select "li code", text: "utm_campaign"
    assert_select "p", text: /don’t store your name, IP address, the page that referred you/
    assert_select "p", text: /PostgreSQL database.*encrypted backups/
    assert_select "#privacy-deletion a[href='mailto:privacy@operator.example']"
    assert_select "#privacy-deletion [role=alert]", count: 0
    assert_select "link[rel=stylesheet][href*='/assets/application']", count: 0

    get root_path
    assert_select "footer nav a[href=?]", privacy_path, text: "Privacy"
  end

  test "privacy page states clearly when no operator contact is configured" do
    with_privacy_contact(nil) do
      get privacy_path
    end
    assert_response :success
    assert_select "#privacy-deletion [role=alert]", text: /No privacy contact has been configured/
    assert_select "#privacy-deletion a[href^='mailto:']", count: 0
  end

  test "waitlist records are not readable, exportable or removable over the web" do
    WaitlistSignup.create!(email_address: "visitor@example.com")
    [ [ :get, "/waitlist" ], [ :get, "/waitlist.csv" ], [ :get, "/waitlist/export" ], [ :delete, "/waitlist" ],
      [ :patch, "/waitlist" ] ].each do |verb, path|
      send(verb, path, params: { email_address: "visitor@example.com" })
      assert_response :not_found
    end
    assert WaitlistSignup.exists?(email_address: "visitor@example.com")
  end

  test "email parameters and model attributes are filtered from routine logs" do
    filter = ActiveSupport::ParameterFilter.new(Rails.application.config.filter_parameters)
    assert_equal "[FILTERED]", filter.filter("email_address" => "private@example.com")["email_address"]
    assert_includes WaitlistSignup.filter_attributes.map(&:to_s), "email"
  end

  test "protected surfaces still require authentication" do
    [ dashboard_path, projects_path, integrations_path, workers_path, browser_sessions_path, machine_login_confirmation_path ].each do |path|
      get path
      assert_redirected_to sign_in_path
    end
    patch current_organization_path, params: { organization_id: 1, authenticity_token: csrf_token }
    assert_redirected_to sign_in_path
    delete session_path, params: { authenticity_token: csrf_token }
    assert_redirected_to sign_in_path
  end

  private

  def csrf_token
    get root_path
    css_select("meta[name=csrf-token]").first["content"]
  end

  def submit_email(email, website: "", signup_form: nil, headers: {}, **attribution)
    token = csrf_token
    post waitlist_path, params: { email_address: email, website: website, signup_form: signup_form, authenticity_token: token, **attribution }.compact, headers: headers
  end

  def with_privacy_contact(contact)
    original = Rails.configuration.x.waitlist_privacy_contact
    Rails.configuration.x.waitlist_privacy_contact = contact
    yield
  ensure
    Rails.configuration.x.waitlist_privacy_contact = original
  end
end
