# External GitHub transport for the real Rails/worker process seam. Rails token
# permission, repository binding and ownership decisions stay in production code.
require_relative "../../config/boot"
require "active_support"
require "openssl"

ActiveSupport.on_load(:after_initialize) do
  if Rails.env.test?
    File.open(ENV.fetch("WORKER_SEAM_BOOT_LOG"), "a") { |file| file.puts SecureRandom.uuid } if ENV["WORKER_SEAM_BOOT_LOG"]
    transport = lambda do |method:, uri:, headers:, body:|
      if method == :delete && uri.path == "/installation/token"
        if ENV["WORKER_SEAM_AUTHORITY_DIR"]
          digest = Digest::SHA256.hexdigest(headers.fetch("Authorization").delete_prefix("Bearer "))
          File.write(File.join(ENV.fetch("WORKER_SEAM_AUTHORITY_DIR"), digest), "revoked")
        end
        next Github::Client::Response.new(status: 204, headers: {}, body: "")
      end
      if method == :get && ENV["WORKER_SEAM_AUTHORITY_DIR"]
        target = File.read(File.join(ENV.fetch("WORKER_SEAM_AUTHORITY_DIR"), "github-url")).strip
        response = Net::HTTP.get_response(URI("#{target}#{uri.request_uri}"))
        next Github::Client::Response.new(status: response.code.to_i, headers: response.to_hash.transform_values(&:first), body: response.body)
      end
      raise "unexpected seam GitHub request: #{method} #{uri.path}" unless method == :post && uri.path == "/app/installations/9001/access_tokens"
      request = JSON.parse(body)
      Github::Client::Response.new(status: 201, headers: {}, body: {
        token: "external-github-#{SecureRandom.hex(12)}", expires_at: 10.minutes.from_now.iso8601,
        permissions: request.fetch("permissions"), repositories: request.fetch("repository_ids").map { |id| { id: id } }
      }.to_json)
    end
    Github.client = Github::Client.new(app_id: "123", app_private_key: OpenSSL::PKey::RSA.new(2048).to_pem, transport: transport)
  end
end
