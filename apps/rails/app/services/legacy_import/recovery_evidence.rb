require "digest"
require "json"

module LegacyImport
  # An operator-captured sidecar keeps provider reads and backup verification
  # outside the read-only source transaction and records the approved recovery.
  # The privileged release operator authenticates approval and provider evidence;
  # this class validates their recorded shape and the retained archive's integrity.
  class RecoveryEvidence
    class Invalid < StandardError; end

    attr_reader :report

    def self.load(path)
      new(Pathname(path))
    end

    def initialize(path)
      raise Invalid, "recovery evidence is too large" if path.size > 1.megabyte

      document = JSON.parse(path.read)
      archive = document.fetch("archive")
      approved_at = Time.iso8601(document.fetch("approved_at"))
      retained_until = Time.iso8601(archive.fetch("retained_until"))
      approved_by = document.fetch("approved_by")
      unless document.fetch("schema_version") == 1 && approved_by.is_a?(String) &&
          approved_by.match?(/\A[A-Za-z0-9_.@-]{1,100}\z/) && approved_at <= Time.current && retained_until > Time.current
        raise Invalid, "recovery evidence requires owner approval and unexpired archive retention"
      end
      archive_path = Pathname(archive.fetch("path")).expand_path(path.dirname)
      checksum = archive.fetch("sha256")
      unless checksum.is_a?(String) && checksum.match?(/\A[0-9a-f]{64}\z/) &&
          archive_path.file? && Digest::SHA256.file(archive_path).hexdigest == checksum
        raise Invalid, "retained archive checksum does not match"
      end

      @identities = {}
      document.fetch("repository_identities").each do |repository|
        name = repository.fetch("full_name")
        id = repository.fetch("id")
        unless name.is_a?(String) && name.match?(/\A[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\z/) &&
            id.is_a?(Integer) && id.positive? && !@identities.key?(name.downcase) && !@identities.value?(id.to_s)
          raise Invalid, "repository identities must be unique GitHub names and positive numeric IDs"
        end
        @identities[name.downcase] = id.to_s
      end
      @report = {
        evidence_sha256: Digest::SHA256.file(path).hexdigest,
        archive_sha256: checksum,
        retained_until: retained_until.iso8601,
        approved_by: approved_by,
        approved_at: approved_at.iso8601,
        repository_identities: @identities.dup
      }
    rescue JSON::ParserError, KeyError, TypeError, ArgumentError, NoMethodError, Errno::ENOENT, Errno::EACCES
      raise Invalid, "recovery evidence is invalid or unavailable"
    end

    def repository_id(full_name)
      @identities[full_name.downcase]
    end
  end
end
