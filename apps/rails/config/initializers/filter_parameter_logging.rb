# Be sure to restart your server when you modify this file.

# Configure parameters to be partially matched (e.g. passw matches password) and filtered from the log file.
# Use this to limit dissemination of sensitive information.
# See the ActiveSupport::ParameterFilter documentation for supported notations and behaviors.
Rails.application.config.filter_parameters += [
  :passw, :email, :secret, :token, :_key, :crypt, :salt, :certificate, :otp, :ssn, :cvv, :cvc,
  :outcome, :failure,
  /\A(?:prompt|stdout|stderr|source|patch|diff|full_diff|repository_secret)\z/i,
  /\Acode\z/i, /\Acode_verifier\z/i, /\Aauthorization\z/i, /signature/i
]
