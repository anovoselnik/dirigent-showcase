class WaitlistsController < ApplicationController
  include MarketingPage
  skip_before_action :require_authentication, only: :create
  SIGNUP_FORMS = %w[waitlist closing-waitlist].freeze
  # Runs before the rate limiter so every response returns to the submitted form.
  prepend_before_action :identify_signup_form, only: :create
  rate_limit to: 5, within: 1.minute, only: :create, with: :render_rate_limit

  def create
    email = params[:email_address]
    # Bound raw input before normalization; reject structured parameters too.
    unless email.is_a?(String) && email.bytesize <= 254 && [ nil, "" ].include?(params[:website])
      return render_invalid
    end

    @attribution = WaitlistSignup.attribution_from(params)
    signup = WaitlistSignup.new(email_address: email, **@attribution)
    return render_invalid unless signup.valid?

    # The unique index resolves concurrent submissions without an error. Success
    # follows the committed insert and lookup of the persisted normalized address.
    # A repeated signup keeps its original attribution. The fragment targets the
    # submitted form's confirmation so a full page load focuses it.
    WaitlistSignup.register!(signup.email_address, @attribution)
    redirect_to root_path(anchor: "#{@signup_form}-status"), status: :see_other,
      flash: { waitlist_success: @signup_form }
  rescue ActiveRecord::ActiveRecordError
    # Never include the exception or submitted address in logs or the response.
    @signup_error = "We couldn’t save your signup. Please try again."
    render "marketing/show", status: :service_unavailable
  end

  private

  # Unknown or missing values fall back to the introduction form.
  def identify_signup_form
    @signup_form = SIGNUP_FORMS.include?(params[:signup_form]) ? params[:signup_form] : SIGNUP_FORMS.first
  end

  def render_invalid
    @signup_error = "Enter a valid email address, up to 254 characters, and try again."
    render "marketing/show", status: :unprocessable_content
  end

  def render_rate_limit
    response.set_header("Retry-After", "60")
    @signup_error = "Too many attempts. Please wait a minute and try again."
    render "marketing/show", status: :too_many_requests
  end
end
